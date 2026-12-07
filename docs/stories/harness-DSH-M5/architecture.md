# harness:DSH-M5 -- Architecture: the later scope (P2) and milestone M5

> **Story.** "clone deepseek harness, given context in docs\harness of this repo, and
> design and impl doc, i want you to follow impl. This story is milestone M5 of dsh
> (impl.md stages DH-S-49 to DH-S-59), following harness:DSH-M1. Its tech spec is
> docs/stories/harness-DSH-M5/tech-spec.md."
>
> **Authority.** [`docs/harness/impl.md`](../../harness/impl.md) sec. 3.3 (milestone M5),
> sec. 3.4 (runtime prerequisites), sec. 4 (the P2 deliverables),
> [DH-S-49](../../harness/impl.md#dh-s-49) to [DH-S-59](../../harness/impl.md#dh-s-59),
> sec. 7.1 (environments E1 to E8), sec. 7.2 (run procedure), sec. 7.4 (guarded
> scenarios), sec. 9.1 (defaults the owner has not confirmed), sec. 9.2 (open
> matters), sec. 10.3 (held open H-15..H-20) and sec. 10.4;
> [`docs/harness/design.md`](../../harness/design.md) sec. 4.2 (package families,
> `internal/x/...` default-off entries, `internal/update`), sec. 6 (security model) and
> the decision records DH-ADR-9, -11, -19, -23, -25, -27, -29, -30, -31, -32, -36, -37,
> -38, -41; the area specifications named per component in sec. 3.3
> (`docs/harness/areas/x-*.md`, `host-telemetry.md`, `llm.md`, `session-store.md`,
> `subagent-team.md`, `mcp-lsp-web-connector.md`, `extensions.md`, `boot.md`, ...).
> Where this document and those disagree, impl.md and the area specification win and
> this document is corrected.
>
> **Sibling plan documents** (written in parallel; this document does not repeat them):
> `docs/stories/harness-DSH-M5/tech-spec.md` (requirements, owner decisions, environments),
> `docs/stories/harness-DSH-M5/implementation-plan.md` (step order and commits),
> `docs/stories/harness-DSH-M5/e2e-scenarios.md` (scenario texts and run schedule). None
> of the three existed when this iteration was written (I-1), so they are named as code
> spans, not links: the site build fails on a link to a missing page (TEC-4a, I-10).
> Earlier milestones: [M1](../harness-DSH-M1/architecture.md) (C01..C30),
> [M2](../harness-DSH-M2/architecture.md) (C31..C57),
> [M3](../harness-DSH-M3/architecture.md) (C58..C86),
> [M4](../harness-DSH-M4/architecture.md) (C87..C160). Component ids here continue that
> numbering: **M5 adds C161 to C243**. Contract rows use the prefix **M5-TC-** so they
> never collide with M4's TC-01..TC-58.

ASCII only (DC-6). "sec." means section.

---

## 0. Situation report

| Item | State at the start of M5 (verified on this branch, commit `72d3cd0c`) |
|---|---|
| What M1..M4 left in the tree | One binary `dsh` (`src/harness/cmd/dsh`), module `src/harness` with the families `agent`, `boot`, `cli`, `connect`, `context`, `delegate`, `host`, `human`, `llm`, `media`, `release`, `session`, `storage`, `tools`, `ui`, `util`, `wire`, `world` and `testkit` under `src/harness/internal`. Present and extended by M5: `host/sharing` (the outbound-consent gate, per-kind permits and the one off-switch), `host/telemetry` (+`otlplog`), `human/feedback` (held open H-15), `human/identity`, `human/secret`, `ui/sessionpanel` (H-20), `ui/settings/connections.go` (H-16, H-17), `ui/work/run` (H-18), `ui/work/trajectory`, `ui/product`, `ui/msg`, `delegate/workflow/{engine,tools}` (foreground only), `delegate/subagent{,/local,/tools}`, `connect/mcp{,/conn,/fleet,/resources}`, `connect/web{,/tools,/guard,/httpfetch,/deepseekapi}`, `world/fs/tools`, `world/ssh{,/helper,/remotefs}`, `world/terminal`, `media/office{,/soffice}`, `storage/attachments`, `context/sessionref`, `session/title`, `wire/{acpwire,sdkserver,plugin/host}`, `boot/plugins/tool`, `boot/agentpreset/presets/{minimal,script,standard}.yml`, `boot/profile/bundles/*.yml`; gate tooling `tools/harness-gate/{closure,guarded,acceptance,candidate,...}` with lanes `lanes/win.ps1` and `lanes/wsl.sh` |
| What is absent (all NEW in M5) | No `internal/x/` directory at all; no `internal/update`; no `host/telemetry/report`, `host/openpath`, `host/inspect`; no `session/upload`, `session/logupload`, `session/upstreamimport`; no `llm/provider/{bedrock,vertex,azureentra}`; no `delegate/subagent/{external,sdkchild,acp,claudecode,codex}`; no `connect/{mcp/oauth,connector,lsp}`, `connect/web/deepseeksearch`; no `context/{compact/recall,tmux}`; no `storage/attachments/quarantine`; no `media/{browser,computer}`; no `wire/tsgen`, no `src/harness/clients/typescript` (only the hand-written `src/sdk/typescript/protocol.ts`); no `ui/{usage,openin,connectionspage,settingspage}`; no `presets/creator.yml` |
| What M5 adds | The P2 deliverables of DH-S-49..DH-S-57 (impl.md sec. 4; 89 steps, 80 distinct step-leading `DH-D-*` ids, 3 of them withdrawn at S51 by DH-ADR-41), the four held-open P1/P2 closures (H-15, H-20 at 50.8; H-16, H-17, H-18 at 52.13), the acceptance stage DH-S-58 (46 real-environment scenarios, steps 58.1..58.19) and the known-limits stage DH-S-59 (204 carried ledger rows: 56 platform limits, 148 scope boundaries) |
| What M5 proves | Build stages close on gate rows (in-process, golden, ephemeral services) and their guarded batches **50.9, 52.14, 54.7, 56.10** (51.6 is withdrawn by DH-ADR-41). DH-S-58 runs the 46 scenarios against real accounts, real installed runtimes, a real browser under the harness's control, a real computer-use provider, a real webhook delivery and a second person's browser. DH-S-59 publishes every carried row on the known-limits pages and re-runs DH-D-TOOLCHAIN-10 against `trace/fragments/K2.jsonl` |
| What M5 enables | **Milestone M5** (impl.md sec. 3.3): the later scope, each feature enabled on the platforms its scenarios passed on. It lifts M4's disabled list through the enabling ids of the M4 enabling table (`docs/stories/harness-DSH-M4/evidence/enabling-table.md`): **M5-L-2** (WEBAPP-5 update path, `DH-E-WEBAPP-3` at 50.9), **M5-L-3** (H-15..H-18, H-20), **M5-L-4** (HOST-4..6, UISET-3, HUMAN-10, UIWORK-4/6/7 through `DH-E-HOST-3`, `DH-E-UISET-2`, `DH-E-HUMAN-5`, `DH-E-UIWORK-2` in S58), **M5-L-5** (the model-attached plugin, `isolation: worktree`, `dsh update`), **M5-L-6** (P0 deliverables HOST-4, HOST-8, UISIDE-8 whose last scenario runs in S58, impl.md sec. 10.4 S-1). M5-L-1 (vendor-account sign-in) is withdrawn by DH-ADR-41 |
| Entry prerequisite | **DH-S-48 closed** (entry line of DH-S-49 and DH-S-50; DH-S-58 needs it too). **Today it is not**: `docs/stories/harness-DSH-M4/evidence/DH-S-48.md` reads "Closure status: open" (entry refused with 10 blockers: S40..S47 not built, S39 not closed, S22 open), and `test/harness/acceptance-index.yaml` still reads `built-through: DH-S-11`. Per **D-M5-1** (sec. 0.1) M5 is built and gate-tested now; closures and S58/S59 wait |
| Owner decisions in force (inherited) | `platforms-windows-wsl` (gate lanes Windows native and Linux under WSL), `macos-return-stage` (macOS out of scope; rows recorded `not run (macos-return-stage)`, never pass or skip; M4 D-2), `models-signed-in-claude-copilot` (real-model checks only through the user's signed-in Claude Code or Copilot client, DH-ADR-41, OWNER-2), M4 D-3 (an API key only at run time, on an owner-approved machine, for S32 and S39 runs only), M4 D-4 (GitHub Releases for binaries, GitHub Pages for the website, Windows-only signing, no macOS asset), M4 D-5 (Python wheel is a GitHub Release asset only), `go-floor-1-27-4`; DH-ADR-27 (the off-switch stops senders only), DH-ADR-29 (only `workflow` hands its token to a job), DH-ADR-30 (session attachment only), DH-ADR-31 (hooks confined unless `confine: none`), DH-ADR-32 (update check and client version are senders), DH-ADR-36 (web translation not shipped), DH-ADR-37 (no relay; viewers only watch), DH-ADR-38 (code-host UI shows status only), DH-ADR-41 (providers arrive authenticated) |
| Operator decisions for M5 | Five collisions between M5 obligations and owner decisions were put to the operator and are **answered** (D-M5-1..D-M5-5, sec. 0.1). One question is still open: the production update key (Q `m5-update-key`, O-1) |

### 0.1 Operator decisions for M5 (answered)

These answers are binding on this document and on the sibling plan documents. Every
later reference uses the decision id.

| Id | Question | Answer | Effect in this architecture |
|---|---|---|---|
| D-M5-1 | `m5-entry`: M4 is not reached (DH-S-48 open, `built-through: DH-S-11`); how strict is the M5 entry? | **Build and gate-test M5 stages now; stage closures and S58/S59 wait for DH-S-48** | Steps 49.1..57.x may be built and their `gate` rows (in-process, golden, TEC-2 services) run and merged now. C238 refuses every M5 **stage closure record**, every guarded-batch record that counts toward a closure (50.9, 52.14, 54.7, 56.10), and any DH-S-58 or DH-S-59 run while DH-S-48 is not closed. A guarded run made earlier is a rehearsal and is re-run after DH-S-48 closes |
| D-M5-2 | `m5-macos-scope`: macOS parts of S58 under `macos-return-stage` | **Keep `macos-return-stage`**: macOS rows recorded `not run (macos-return-stage)`; features stay disabled on macOS | No macOS host in TEC-3. The macOS third of `DH-E-ELECTRONUPDATER-2`, macOS-only computer-use drivers and macOS rows of `DH-E-HOST-10` are `not run`; C238 writes each M5 feature into the enabling table with macOS disabled |
| D-M5-3 | `m5-cloud-and-vendor-credentials`: cloud and vendor credentials | **Use only the signed-in Claude Code / Copilot routes; cloud scenarios stay open** | No cloud account and no vendor API key is supplied. 58.1 (`DH-E-LLM-7`, `-8`, `-9`) and the vendor-key scenarios (50.9 `DH-E-STORE-4`, 58.19 `DH-E-CONNECT-8`) are recorded `open (credential policy)`. They are **kept in the ledger as open rows** for a later stage, not dropped. Their features stay disabled (LLM-7/8/9 stay behind their build tags and out of every release; STORE-9 contribution and vendor search stay off). Every scenario that only needs "a model" runs on `service:model-route-claude-code` / `-copilot` (R-9) |
| D-M5-4 | `m5-pysdk-5-scope`: scope of PYSDK-5 | **Accept the scope as written in the Python SDK area spec** | DH-ADR-PYSDK-8 is accepted: DH-D-PYSDK-5 (a Python function offered to the model as a tool: handshake declaration, dispatcher handler kind, result encoding through the generated types) is built in 52.4 as C190, done when `DH-T-PYSDK-14` (M5-TC-16) and `DH-E-PYSDK-4` (58.6, M5-TC-49) pass |
| D-M5-5 | `m5-external-environments`: S58 external environments | **Drop scenarios whose environment is unavailable** | A scenario whose TEC-3 service cannot be obtained is recorded `dropped (environment unavailable: <service>)` with the preflight record as evidence, is removed from the DH-S-58 exit set, and its feature is listed **disabled** in the M5 enabling table. It is never `passed` and never `skip`. D-M5-3's credential rows are the exception: they are `open`, not dropped |

**S58 and guarded-row outcome vocabulary** (C238 accepts only these; F17, TEC-5):

| Outcome | When | Counts toward DH-S-58 closure | Feature |
|---|---|---|---|
| `passed` | preflight passed and every Then holds | yes | enabled on that platform |
| `fail` / `fail (preflight: <service>)` | a Then fails, or the preflight of an environment that **was** obtained fails | blocks closure until re-run | disabled |
| `dropped (environment unavailable: <service>)` | D-M5-5: the environment could not be obtained | removed from the exit set | disabled, listed in the enabling table |
| `open (credential policy)` | D-M5-3: cloud and vendor-key scenarios | removed from the exit set; carried as an open ledger row | disabled |
| `not run (macos-return-stage)` | D-M5-2: the macOS part of a scenario | removed from the exit set | disabled on macOS |

DH-S-58 therefore closes when every scenario left in its exit set has `passed`; M5 is
reached with the dropped, open and macOS features disabled. This is the reading of
D-M5-3 and D-M5-5 together. "Stay open" is read as an open ledger row that does not
block DH-S-58, because D-M5-5 already lets DH-S-58 close without unavailable
environments.

---

## 1. Scope

### 1.1 Stages and deliverables

| Stage | Theme | Deliverables built | Guarded in stage | Closes on |
|---|---|---|---|---|
| [DH-S-49](../../harness/impl.md#dh-s-49) | Later framework pieces and small tools | CORDIS-6, CORDIS-11, LOADER-9, LOADER-14 (one tagged `src/go` change, first); FS-8, CONTEXT-10, STORAGE-10, SANDBOX-10, CONTEXT-11, CONTEXT-12, CONNECT-10 (U-K1-7, U-K2-14), CONNECT-11 (`UP-DEBT-found.Q3.8`), MEDIA-7, SDK-11, EXT-9 (steps 49.1..49.15) | none (`DH-E-CONTEXT-6`, `DH-E-CONNECT-8`, `DH-E-MEDIA-6` run in 58.19) | M5-TC-01..M5-TC-06 |
| [DH-S-50](../../harness/impl.md#dh-s-50) | Opt-in senders, uploads, the upstream importer and the updater | HOST-6, UICORE-9, VIEW-9, STORE-9 (U-K1-11), STORE-10, HOST-9, CLI-8 + WEBAPP-10; 50.8 closes H-15 (HUMAN-10) and H-20 (UISIDE-9) | 50.9 `DH-E-STORE-3`, `DH-E-STORE-4`, `DH-E-VIEW-4`, `DH-E-ELECTRONUPDATER-2`, `DH-E-WEBAPP-3` | M5-TC-07..M5-TC-13; 50.9 |
| [DH-S-51](../../harness/impl.md#dh-s-51) | Cloud-platform model credentials | LLM-7 Bedrock, LLM-8 Vertex, LLM-9 Azure Entra, each behind a build tag (DH-ADR-25). 51.4..51.6 withdrawn by DH-ADR-41 | none (51.6 withdrawn) | M5-TC-14 |
| [DH-S-52](../../harness/impl.md#dh-s-52) | External children, client tools, connectors, language servers, authored plugins | SUBAGENT-7 (U-K1-4), SUBAGENT-8, SDK-7, PYSDK-5, CONNECT-4, CONNECT-9, CONNECT-5 (U-K1-6), EXT-7, EXT-8, PTC-6 (DH-ADR-29), BOOT-10 (DH-ADR-30), BUNDLE-10; 52.13 closes H-16, H-17 (UISET-7) and H-18 (UIWORK-6) | 52.14 `DH-E-BOOT-5`, `DH-E-EXT-3`, `DH-E-CONNECT-3`, `DH-E-UISET-5` | M5-TC-15..M5-TC-23; 52.14 |
| [DH-S-53](../../harness/impl.md#dh-s-53) | Browser use, computer use and voice | MEDIA-5, MEDIA-6, XCUA-1..XCUA-5 (DH-ADR-19) | none | M5-TC-24..M5-TC-26 |
| [DH-S-54](../../harness/impl.md#dh-s-54) | Worktrees and code-host status | XFORGE-1..XFORGE-6 (U-K2-12 in 54.5), SUBAGENT-10 (54.8, `isolation: worktree`, U-K1-3) | 54.7 `DH-E-XFORGE-1`, `-2`, `-4`, `DH-E-SUBAGENT-7`, `DH-E-XFORGE-3` | M5-TC-27..M5-TC-30; 54.7 |
| [DH-S-55](../../harness/impl.md#dh-s-55) | Hooks, automatic review, webhooks, loops, OAR, agent terminals | XHOOKS-1..XHOOKS-8 (DH-ADR-31, DH-ADR-23) | none | M5-TC-31..M5-TC-35 |
| [DH-S-56](../../harness/impl.md#dh-s-56) | Inspector, timeline, recall, chat import | XINSPECT-1..XINSPECT-7, UIWORK-2, UIWORK-3 | 56.10 `DH-E-XINSPECT-4` | M5-TC-36..M5-TC-40; 56.10 |
| [DH-S-57](../../harness/impl.md#dh-s-57) | Live sharing, translation, recommendations, remaining UI | XSHARE-1..XSHARE-3 (DH-ADR-37), XMISC-1..XMISC-6 (DH-ADR-36, U-K2-13 in 57.4), UICHAT-9, UISET-10, UICORE-10 | none | M5-TC-41..M5-TC-46 |
| [DH-S-58](../../harness/impl.md#dh-s-58) | Acceptance of the later scope in real environments | 46 scenarios in steps 58.1..58.19, by environment | -- | M5-TC-47..M5-TC-52 (provided services, preflighted) |
| [DH-S-59](../../harness/impl.md#dh-s-59) | Known limits and scope boundaries (host, UI, experimental) | 204 carried rows from `docs/harness/debt/carried-host-ui-experimental.md` sec. 4 and sec. 5 (steps 59.1..59.14) and the second run of DH-D-TOOLCHAIN-10 (59.15) | -- | M5-TC-53..M5-TC-55 |

**Milestone M5 is reached** when DH-S-58 and DH-S-59 are closed (impl.md DH-S-59
"Kind and priority"). Under D-M5-5 a scenario whose environment is not obtained is
`dropped` and its feature stays disabled; under D-M5-3 the cloud and vendor-key
scenarios are `open (credential policy)` with their features disabled. Neither is a
pass, and neither blocks DH-S-58 (sec. 0.1 outcome table).

### 1.2 Held-open deliverables closed here

| Held | Deliverable | Closed by | Component |
|---|---|---|---|
| H-15 | DH-D-HUMAN-10 feedback can attach a confirmed upload | 50.8 | C182 |
| H-20 | DH-D-UISIDE-9 session panel gains "open in" | 50.8 | C183 |
| H-16, H-17 | DH-D-UISET-7 connections section links accounts and connectors | 52.13 | C199 |
| H-18 | DH-D-UIWORK-6 a background run's job on the run node | 52.13 | C200 |

H-19 is withdrawn in impl.md sec. 10.3: "the update notice is now P2 WEBAPP-10
(DH-S-50)", so it is delivered as C181 in step 50.7, not as a held-open closure.

### 1.3 Out of scope

- **Withdrawn by DH-ADR-41:** DH-D-LLM-10 (model-vendor OAuth), DH-D-UISET-5
  (vendor-account panel), scenarios `DH-E-HUMAN-4` and `DH-E-LLM-10` (steps
  51.4..51.6). No component registers a sign-in flow, a sign-in callback route or an
  account credential kind (INV-M5-11).
- **Dropped by decision:** the relay of live sharing (DH-ADR-37); host-side writes to
  a code host (DH-ADR-38); the Claude Code mods bridge (DH-ADR-XHOOKS-3, impl.md
  sec. 9.1); action cards, personalised pages and the badge skill (DH-S-57 entry,
  unconfirmed defaults); the Stagehand AI browser layer and the mandatory-update
  service (DH-ADR-24); the web translation provider in the shipped bundle
  (DH-ADR-36: specified and built, never mounted by a shipped layer).
- **macOS** stays `not run (macos-return-stage)` (D-M5-2).
  A row that names macOS is an excluded row with its feature disabled on macOS.
- **Publishing**: update artifacts are attached to the GitHub Release of DH-S-46 (M4 D-4);
  no new hosting. But DH-S-46's publish step (`tools/harness-gate/publish`,
  `manifest.go`) writes only a **textual release manifest** (assets, SHA-256, module
  tags, licence notices), and its signing (`signtool.go`) signs only `dsh.exe` with
  Authenticode. **No signed update metadata exists today.** M5 adds that
  responsibility as C243 (sec. 3.3, 4.3). The production update key is
  owner-provisioned and is left open (Q `m5-update-key`).

---

## 2. Starting point

### 2.1 Existing packages M5 extends (not replaces)

| Package (under `src/harness/internal` unless noted) | What exists | What M5 adds |
|---|---|---|
| `src/go/cordis` | fibers, effects, services (`context.go`) | `ctx.OnFiber`, `ctx.OnStatus` subscriptions owned by the subscribing fiber (CORDIS-6); `Fiber.Children()`, `Fiber.Provides()` read-only copies under the tree lock (CORDIS-11) |
| `src/go/loader` | layered YAML loader (`loader.go`, `layerset.go`, `merge.go`) | per-field three-way merge (LOADER-9); a group entry mounting a source file as its children (LOADER-14) |
| `world/fs/tools` | `read`, `write`, `edit`, `apply_patch` (DH-ADR-35) | `str_replace_editor` behind the same fence, policy and records (FS-8) |
| `context/sessionref` | `@` mention candidates by title | body-word matches ranked below title matches (CONTEXT-12) |
| `storage/attachments` | content-addressed blobs, image admission | sub-package `quarantine` (STORAGE-10) |
| `world/ssh`, `world/ssh/helper` | yamux over the operator's OpenSSH, helper RPC | remote `Watch` over a separate multiplexed stream with polling fallback and resync after reconnect (SANDBOX-10) |
| `connect/mcp/fleet` | server fleet, tools, resources, `prompts.go` | prompt bridge: `/mcp:<server>:<prompt>` human commands (CONNECT-10, DH-ADR-CONNECT-4) |
| `media/office`, `media/office/soffice` | document conversion through operator-installed LibreOffice (DH-ADR-20) | a worksheet range rendered as one image (MEDIA-7) |
| `wire/plugin/host` | plugin protocol v1 host | fiber-owned event queue, `events/gap`, `AppendPluginRecord`, skill provider registration (EXT-9); `Attach` of a model-authored plugin (EXT-7) |
| `wire/sdkserver` | SDK server on stdio | client-declared tools (`clienttools.go`, SDK-7) |
| `src/sdk/python` | Python SDK (PYSDK-1..4) | tool registration module (PYSDK-5, scope accepted as written, D-M5-4) |
| `delegate/subagent`, `delegate/subagent/tools` | in-process local children | external runner interface; `isolation: worktree` target option (SUBAGENT-10) |
| `delegate/workflow/tools` | foreground `workflow` tool | job form: the call token handed to a registered job (PTC-6, DH-ADR-29) |
| `boot/plugins/tool` | `plugin_manager` list/inspect | `attach`, `detach` in the calling session only (BOOT-10, DH-ADR-30) |
| `boot/agentpreset/presets` | `minimal.yml`, `script.yml`, `standard.yml` | `creator.yml` (BUNDLE-10) |
| `boot/profile/bundles` | `base`, `core`, `optional`, `web`, ... | default-off `x.*.yml` bundles, one per experimental entry (design.md sec. 4.2) |
| `host/sharing` | outbound-consent gate: per-kind permits, the one off-switch (DH-ADR-27) | the M5 sender kinds wired as permits (sec. 4.1) |
| `host/telemetry` | OTLP log exporter (HOST-5) | `report` typed channels (HOST-6) |
| `human/feedback` | local record, withdraw, rate, list (HUMAN-10 local part) | preview and upload through VIEW-9 (closes H-15) |
| `ui/product` | assembled web product, host status (WEBAPP-5 base) | `update.Status` rows and "check now" (WEBAPP-10) |
| `ui/sessionpanel`, `ui/nav`, `ui/side` | session panel (UISIDE-9 base) | "open in", hidden-entry choices (closes H-20) |
| `ui/settings` (`connections.go`) | connections section seam (H-16, H-17) | mounts the renderer of `ui/connectionspage` (UISET-7) |
| `ui/work/run`, `ui/work/trajectory` | foreground run nodes, trajectory pages | background job id on the run node (UIWORK-6); `trajectory/values` (UIWORK-2/3) |
| `ui/msg` | catalogue with English and Chinese | six further languages (UICORE-10) |
| `ui/chat` | transcript, composer island | image lightbox, file download/copy/drag-out (UICHAT-9); `dsh-voice` island host (XCUA-5) |
| `session/title` | title providers | `allprompts` provider (XMISC-4) |
| `cli` (`tree.go`) | fixed command tree (cobra) | `dsh update`, `dsh import upstream` (CLI-8, STORE-10) |
| `tools/harness-gate/closure` | `dhs32.go`, `dhs39*.go`, `dhs48*.go`, `entry.go`, `milestone.go` | `dhs58*.go`, `dhs59*.go`, M5 entry check (C238) |
| `testkit` | `stubmcp`, `stubplugin`, `fakessh`, `fakesoffice`, `browser`, `dshbin`, `launcher`, `temphome`, `golden`, `faultserver`, `egresstest`, `model`, `otlpsink`, `claudestandin` | the M5 fakes of TEC-2 (C241) |

### 2.2 go.mod modules

| Module | Status | Used by | Rule |
|---|---|---|---|
| `github.com/chromedp/chromedp` v0.24.0, `github.com/chromedp/cdproto` v0.160.1 | **present, test-only today** (`internal/testkit/browser`, archtest rule 9) | `x/browsercdp` becomes the one production importer (DH-ADR-XCUA-2) | archtest rule 9 amended to "imported only by `internal/testkit/browser` and `internal/x/browsercdp`"; the default profile mounts no browser provider, so a stock `dsh` never starts Chrome |
| `github.com/klauspost/compress` v1.20.4 | present (`gzhttp`) | `zstd` decoder in `session/upstreamimport` (concatenated Zstandard frames, DH-LIB-NODEZLIBZSTD) | already linked; no new module |
| `github.com/mark3labs/mcp-go` v1.7.0 | present | `connect/mcp/oauth` reuses the client's auth hooks; prompt bridge | sole importer stays `connect/mcp/conn` (archtest M4 rule 1); `oauth` passes through it |
| `github.com/coder/acp-go-sdk` v0.20.0 | present | `delegate/subagent/acp` | sole importer stays `wire/acpwire`; the ACP child uses `acpwire` |
| AWS credential chain + SigV4, Google ADC, Azure Entra (candidates: `github.com/aws/aws-sdk-go-v2/config` + `aws/signer/v4`, `golang.org/x/oauth2/google`, `github.com/Azure/azure-sdk-for-go/sdk/azidentity`) | **new, behind build tags** `dsh_bedrock`, `dsh_vertex`, `dsh_azure` | C184..C186 only | llm.md: "A vendor module is allowed for authentication only, verified and recorded as a library item when the component is specified; none is named here". Each is recorded as a `DH-LIB-*` item at S51 before import; the default build links none (INV-M5-6, M5-TC-14 golden of `go list -deps`) |
| everything else | stdlib | webhook HMAC (`crypto/hmac`, `crypto/sha256`), LSP framing, hook runner, share tokens (`crypto/rand`), update verifier (Ed25519 over the update manifest and the checksum file, `crypto/ed25519`, public key compiled in; DH-ADR-ELECTRONUPDATER-1) and the C243 signer on the release side | no new module |

---

## 3. Components

### 3.1 Package map (NEW marked `+`, extended marked `~`)

```
src/go/
  ~ cordis/                 C161 fiber-owned subscriptions, read-only accessors
  ~ loader/                 C162 per-field merge, mounted group entries
src/sdk/
  ~ python/                 C190 tool registration module (PYSDK-5)
src/harness/
  + clients/typescript/     C172 generated TS declarations and stubs
  internal/
    boot/
      ~ plugins/tool/       C197 plugin_manager attach/detach
      ~ agentpreset/presets/  + creator.yml (C198)
      ~ profile/bundles/      + x.*.yml default-off bundles (C234 and per x entry)
    cli/                    ~ tree.go: `dsh update` (C180), `dsh import upstream` (C178)
    + update/               C180 manifest check, verifier, single-file swap
    context/
      + compact/recall/     C164   + tmux/ C165   ~ sessionref/ C166
    storage/attachments/
      + quarantine/         C167
    world/
      ~ fs/tools/           C163 str_replace_editor
      ~ ssh/, ssh/helper/   C168 remote Watch
    connect/
      ~ mcp/fleet/          C169 prompt bridge
      + mcp/oauth/          C191
      + connector/{,hosted,cliaccount,skillset}/   C192
      + lsp/{,stdio,tool}/  C193
      + web/deepseeksearch/ C170
    media/
      ~ office/, office/soffice/   C171 range image
      + browser/{,tools}/   C201   + computer/{,tools}/ C202
    wire/
      + tsgen/              C172
      ~ plugin/host/        C173 (EXT-9), C194 (EXT-7)
      ~ sdkserver/          C189 clienttools.go
    host/
      + telemetry/report/   C174   + openpath/ C179   + inspect/{,tool}/ C195
      ~ sharing/            sender kinds of sec. 4.1
    session/
      + upload/ C176  + logupload/ C177  + upstreamimport/ C178
      ~ title/  + title/allprompts/ C232
    llm/provider/
      + bedrock/ C184  + vertex/ C185  + azureentra/ C186   (build tags)
    delegate/
      ~ subagent/, subagent/tools/   C187 runner seam, C213 isolation: worktree
      + subagent/{external,sdkchild,acp}/   C187
      + subagent/{claudecode,codex}/        C188
      ~ workflow/tools/     C196 background job form
    human/
      ~ feedback/           C182
    ui/
      + usage/ C175   + openin/ C183   + connectionspage/ C199   + settingspage/ C236
      ~ product/ C181   ~ sessionpanel/,nav/,side/ C183   ~ settings/ C199
      ~ work/run/ C200  ~ work/trajectory/ + values/ C224
      ~ chat/ C235      ~ msg/ C237
    + x/                    experimental, one sub-package per feature, default-off
      computermcp/ C203  browsercdp/{,launch}/ C204  browsermcp/ C205
      speech/{,core,command,remote}/ C206  voiceinput/ C207
      worktree/{,tools}/ C208  forge/ C209  forge/{github,gitlab}/ C210
      forge/bind/ C211  forge/ui/ C212
      hooks/{,dialect}/ C214  autoreview/ C215  webhook/ C216  webhook/github/ C217
      ralph/ C218  oar/ C219  termtools/ C220
      inspect/ C221  inspect/profile/ C222  stats/ C223  timeline/ C225
      recall/ C226  chatimport/ C227
      sessionshare/ C228  translate/{,model}/ C229  translate/web/ C230
      translate/view/ C231  featureguide/ C233
    testkit/
      + m5 fakes (C241): stubforge, stubacp, stublsp, stubhook, webhooksender,
        updatefeed, cloudcred, uploadsink, speechstub, cdpstub, oarstub
tools/harness-gate/
  ~ closure/                C238 dhs58*.go, dhs59*.go, M5 entry
  ~ analyzers/ (layercheck) C242 M5 archtest and egress-census rules
  ~ publish/                C243 update.json + checksums + Ed25519 signatures (NEW files)
src/harness/test/e2e/
  + harness-DSH-M5/         C239 Gherkin suites; scenario files under -tags scenario
docs/harness/limits/ (existing, S47 pages) C240 S59 pages added by `harness-trace limits`
```

### 3.2 Process picture

```
                 owner browser (loopback or LAN)        viewer browser (2nd machine)
                        |  owner cookie                         | share-viewer cookie
                        v                                       v
+------------------------------------ dsh web (one host process) ------------------------------+
| routes/access  --> ui/* (product, sessionpanel, connectionspage, settingspage, work/*)        |
|                --> x/forge/ui, x/inspect, x/timeline, x/sessionshare (viewer: 4 routes only)  |
| agent loop --> tool pipeline (policy, guards, approval) --> tools of every entry below        |
| host/sharing gate: all 13 registry kinds + off-switch --> util/egress census --> network     |
|   M5 senders (8 kinds): telemetry/report, session/upload, session/logupload, human/feedback, |
|            update (check), x/translate/web, x/speech/remote                                  |
| update (dsh update in CLI; check in web) --> release host (GitHub Releases, D-4)             |
| x/webhook/github listener (own port, serves nothing else) <-- GitHub deliveries (HMAC)      |
+--+---------+-----------+-----------+-----------+-----------+-----------+-----------+---------+
   | owns    | owns      | owns      | owns      | owns      | owns      | owns      | owns
   v         v           v           v           v           v           v           v
 dsh child  ACP agent  claude /    OAR (Node,  Chrome via  computer-  language   hook cmds
 (sdkchild) (acp)      codex CLI   unconfined, CDP pipe    use MCP    servers    (confined
                       (children)  DH-ADR-23)  (browsercdp) (Cua)     (lsp)      unless
 gh / glab (status reads, user's sign-in)    git worktree ops    speech recogniser  confine:none)
 cloud credential chains (AWS / GCP ADC / Entra) read in-process by build-tagged providers
```

Every child is started through `world/subprocess` (`subprocess.HostKey` for host-side
programs). With **one intentional exception** the host owns the child's life and the
stop ladder of `execution.md` applies (DH-ADR-4).

**Exception: "open in" (C179).** The editor, terminal or file manager is started with
`subprocess.Spec.Detach` (DH-LIB-NODEPROC-R12), the same mechanism the existing
browser opener `host/launch/open.go` already uses. It is the user's own application
and is meant to outlive the host. It gets its own session (POSIX) or console and
process group (Windows), no tree owner, and null-device streams. A `Registry` does
not hold it. `StopTree`/`Kill`/`TreeGone` refuse it with `subprocess/detached`, and
neither host stop nor host exit ends it; the host keeps only a reaper. Lifecycle
proofs therefore cover owned children only (INV-M5-5). Detached launches get their
own invariant (INV-M5-17).

OAR and Chrome are owned but started unconfined, and reported so (DH-ADR-23,
DH-ADR-XCUA-2; known-limit rows 59.10, 59.12).

### 3.3 Component table

| Id | Component | Package | Deliverables | Responsibility | Spec |
|---|---|---|---|---|---|
| C161 | Fiber subscriptions and accessors | `src/go/cordis` | CORDIS-6, CORDIS-11 | `ctx.OnFiber`/`ctx.OnStatus` registered as effects that end with the subscriber; `Fiber.Children()`/`Provides()` return copies under the tree lock and notify nobody (used by C221) | libs/cordis.md |
| C162 | Loader merge and mounted groups | `src/go/loader` | LOADER-9, LOADER-14 | Runtime and file edits to different fields of one entry both survive; a group entry mounts a file as its children and reloads only the changed child | libs/cordis-loader.md |
| C163 | `str_replace_editor` | `world/fs/tools` | FS-8 | Upstream-compatible editor (null placeholders, relative path refusal, create-if-absent, exactly-one-match) over the same fence, policy and file records | filesystem.md |
| C164 | Compaction recall | `context/compact/recall` | CONTEXT-10 | Two paged read-only tools over the session reader, scoped to the caller's session, rendering surface events compaction replaced (DH-ADR-CONTEXT-10) | context-compaction-skill.md |
| C165 | Terminal location | `context/tmux` | CONTEXT-11 | Optional context line naming the tmux pane, only when the pane answers (not from inherited env alone), refreshed next turn after a move (DH-ADR-CONTEXT-11) | context-compaction-skill.md |
| C166 | Body-word mentions | `context/sessionref` | CONTEXT-12 | Message-body matches as `@` candidates ranked below title matches | context-compaction-skill.md |
| C167 | Attachment quarantine | `storage/attachments/quarantine` | STORAGE-10 | `Quarantine`/`Recover`; unreadable image becomes `attachment/quarantined` + deterministic placeholder; concurrent duplicates yield one event | storage.md |
| C168 | Remote watch | `world/ssh`, `world/ssh/helper` | SANDBOX-10 | Remote provider `Watch` streams helper events on a separate yamux stream, polling fallback, resync after reconnect | sandbox-ssh.md |
| C169 | MCP prompt commands | `connect/mcp/fleet` | CONNECT-10 | `/mcp:<server>:<prompt>` human commands with typed arguments; rendered text sent as the person's message; never a model tool, no subscription (DH-ADR-CONNECT-4) | mcp-lsp-web-connector.md |
| C170 | Vendor model-backed search | `connect/web/deepseeksearch` | CONNECT-11 | Auxiliary request logged before send; structured sources only; unsourced answers kept and labelled `unsourced`; warning after three in a row | mcp-lsp-web-connector.md |
| C171 | Worksheet range image | `media/office`, `media/office/soffice` | MEDIA-7 | Validate sheet/range before `soffice` starts; render one image; never modify the source | document-browser-computer.md |
| C172 | TypeScript client generator | `wire/tsgen`, `src/harness/clients/typescript` | SDK-11 | Generate declarations and stubs from the protocol schema; checked-in copy compared by golden | sdk-acp-typert.md |
| C173 | Plugin fiber ownership | `wire/plugin/host` | EXT-9 | Bounded non-blocking committed-event queue per plugin fiber, `events/gap` on stall, `AppendPluginRecord` with host-set owner segment, `RegisterProvider` under `skills.provide` | extensions.md |
| C174 | Typed telemetry channels | `host/telemetry/report` | HOST-6 | `report.Key`, `report.Declare`: catalogued product and operational events, no free text or identity; `identity.Ensure` on first permitted record; permits `analytics`, `telemetry` | host-telemetry.md |
| C175 | Shell usage counter | `ui/usage` | UICORE-9 | Page-view (closed view set) and shortcut (built-in id or `custom`) events through C174, only when sharing is on | ui-core.md |
| C176 | Consented session upload | `session/upload` | VIEW-9 | `Status`, `Preview(through)`, `Records`, `Authorise`, `Cancel`; upload fold; redactor registry (fingerprinted); uploader sends `(watermark, through]` through the `session-upload` permit; resumes after restart only if fingerprint and digest still match, else `needs-reconfirmation` | session-views.md |
| C177 | Session-log contribution | `session/logupload` | STORE-9 | `logupload.Key`, `RegisterExclusion`; attaches bounded log lines to vendor requests under `session-log-contribution`; acceptance events track highest `seq`; oversized event becomes an elision record (U-K1-11); vendor rejection opens a breaker (DH-ADR-STORE-10) | session-store.md |
| C178 | Upstream format-4 importer | `session/upstreamimport`; command in `cli` | STORE-10 | One-way, outside the store read path (DH-ADR-11): zstd frames, range-encoded sources, translation and conditional `seq` maps; blobs before events, one transaction per session; dry run lists refusals; formats 0..3 refused | session-store.md |
| C179 | Host "open in" | `host/openpath` | HOST-9 | Catalogued editor/terminal/file manager per platform. Started **detached** through `world/subprocess` with `Spec.Detach` (unowned by design, outlives the host, null-device streams, reaper only; allowed by sec. 3.4 rule 7 like the existing `host/launch` browser opener). The argument vector is only the catalogue locator plus a registered workspace path, so no model- or peer-supplied string is used. Locators are refreshed after `RefreshAfter`. Local owner only, absent away from the host | host-telemetry.md |
| C180 | Updater | `internal/update`, `cli` | CLI-8 | `update.check` (off, web host only, permit `update-check`) fetches manifest + signature only; `dsh update` names the address, verifies, swaps one file, needs terminal confirmation unless `--yes`; exposes `update.Status` (DH-ADR-27, -32, DH-ADR-CLI-8) | app-cli.md |
| C181 | Update status in page | `ui/product` | WEBAPP-10 | Two rows (verified result, `RestartPending`) and "check now" (manifest only) through the optional injection WEBAPP-5 left | app-web.md |
| C182 | Feedback upload | `human/feedback` | HUMAN-10 (H-15) | Preview/export from redacted records; upload through C176 `Preview`/`Authorise` | interaction-credentials.md |
| C183 | Session panel "open in" | `ui/sessionpanel`, `ui/openin`, `ui/nav`, `ui/side` | UISIDE-9 (H-20) | Session facts, "open in" via C179 (host only), hidden-entry choices; "Create your plugin" opens a session with the creator preset | ui-sidebar-workspace.md |
| C184 | Bedrock provider | `llm/provider/bedrock` (`dsh_bedrock`) | LLM-7 | AWS standard chain + SigV4 over the Messages driver; component `llm.bedrock`; missing credential fails `llm/missing-credential` before I/O | llm.md |
| C185 | Vertex provider | `llm/provider/vertex` (`dsh_vertex`) | LLM-8 | Google ADC with the Gemini/Messages drivers; project and location are inputs; component `llm.vertex` | llm.md |
| C186 | Azure Entra provider | `llm/provider/azureentra` (`dsh_azure`) | LLM-9 | Entra tokens for Azure OpenAI deployments; refresh once under the cross-process store lock; component `llm.azure-entra` | llm.md |
| C187 | External children | `delegate/subagent/{external,sdkchild,acp}` | SUBAGENT-7 (U-K1-4) | External runner lifecycle; `sdkchild` uses `sdk.Connect` on a matching `dsh` with route/preset/depth/creator and resume; ACP client forwards interactions through `Ask` | subagent-team.md |
| C188 | Claude Code and Codex children | `delegate/subagent/{claudecode,codex}` | SUBAGENT-8 | Installed products as children; usage copied to `subagent/settled`; Codex approvals through `Ask` | subagent-team.md |
| C189 | Client-declared tools | `wire/sdkserver` (`clienttools.go`) | SDK-7 | Declarations at `initialize`; calls traverse the pipeline; disconnect settles `tools/outcome-unknown`; off in shipped profiles until accepted | sdk-acp-typert.md |
| C190 | Python tools | `src/sdk/python` | PYSDK-5 | Python function registration (DH-ADR-PYSDK-8, accepted by D-M5-4), handshake declarations, dispatcher handler kind on a worker thread, cancellation event, duplicate-name rejection; the host side is A20's tool pipeline; done when `DH-T-PYSDK-14` and `DH-E-PYSDK-4` pass | libs/python-sdk.md |
| C191 | MCP OAuth | `connect/mcp/oauth` | CONNECT-4 | PKCE link, refresh, unlink, revoke; tokens only in the secret store (keychain grant); callback on the host listener's `Origin()`; never logged | mcp-lsp-web-connector.md |
| C192 | Connectors | `connect/connector{,/hosted,/cliaccount,/skillset}` | CONNECT-9 | Compiled-in registrants; hosted OAuth, CLI-account (serialized, deadlines, caps) and skill-set (checked archive from a local dir) providers | mcp-lsp-web-connector.md |
| C193 | Language servers | `connect/lsp{,/stdio,/tool}` | CONNECT-5 (U-K1-6) | Own framing, handshake, open-document table, idle timer; rooted fs handle; server runs in the session's world | mcp-lsp-web-connector.md |
| C194 | Model-authored plugin attach | `wire/plugin/host` | EXT-7 | `Attach`: inspect, cap and capability check, owner consent, copy approved bytes, append `plugin-host/attached`, start; resume appends `detached{not-restored}`; headless refuses | extensions.md |
| C195 | Harness inspection | `host/inspect`, `host/inspect/tool`, `wire/plugin` descriptor | EXT-8 | Read-only inventory of components, tools, events and plugin state; `PluginProtocol` schema; `plugin.StateChanged` | extensions.md |
| C196 | Background workflow | `delegate/workflow/tools` | PTC-6 | Job form: the call token is owned by a registered job until it settles or is stopped; outcome `completed`/`killed`/`failed` (DH-ADR-29) | ptc-workflow.md |
| C197 | `plugin_manager` attach/detach | `boot/plugins/tool` | BOOT-10 | Forward to `plugin.Service` with the caller's session; never `config.Service.Apply` (DH-ADR-30) | boot.md |
| C198 | Creator preset | `boot/agentpreset/presets/creator.yml` | BUNDLE-10 | Extends `standard`; adds persona line, `boot.plugins.tool`, embedded `harness-docs` skill | bundle-preset.md |
| C199 | Connections page | `ui/connectionspage`, mounted by `ui/settings/connections.go` | UISET-7 (H-16, H-17) | MCP servers/accounts with phase and actions; web providers with availability reasons | ui-settings-plugins.md |
| C200 | Run node with job | `ui/work/run` | UIWORK-6 (H-18) | Reads four `workflow/*` events and `workflow.runs`; background runs show the job id; members link to child sessions | ui-work.md |
| C201 | Browser-use seam | `media/browser{,/tools}` | MEDIA-5 | `browser.Service` (`Register`, `Status`, `For`), one provider slot, per-session browser, website approval and grant (DH-ADR-33) | document-browser-computer.md |
| C202 | Computer-use seam | `media/computer{,/tools}` | MEDIA-6 | `computer.Service`, app/window grants, desktop lease; no built-in provider (DH-ADR-19) | document-browser-computer.md |
| C203 | Cua Driver adapter | `x/computermcp` | XCUA-1 | One provider over the operator's computer-use MCP; checks recipe tools; says exactly what is missing | x-cua-browser-voice.md |
| C204 | CDP browser provider | `x/browsercdp{,/launch}` | XCUA-2 | Installed Chrome over `--remote-debugging-pipe`, never a port; owner-only profile; guard on every top-level request through `fetch`; downloads denied; `Find/Start/Stop/Sweep` | x-cua-browser-voice.md |
| C205 | Browser MCP swap | `x/browsermcp` | XCUA-3 | Playwright MCP or Chrome DevTools MCP in the same slot, per-session server + guard proxy; passes the browser conformance suite | x-cua-browser-voice.md |
| C206 | Speech | `x/speech{,/core,/command,/remote}` | XCUA-4 | `speech.Service` (`Register`, `Catalog`, `Transcribe`, `Select`); command provider (operator recogniser) or remote (permit `speech-audio`); no persistence of audio or text | x-cua-browser-voice.md |
| C207 | Dictation island | `x/voiceinput` | XCUA-5 | `dsh-voice` island inserts at caret only if the draft revision matches; never sends | x-cua-browser-voice.md |
| C208 | Worktree service | `x/worktree{,/tools}` | XFORGE-1, XFORGE-2 | `Create/Enter/Exit/Restore/ForChild/Of/Pending/Cleanup`; `worktree.ops` journal; cleans only clean, unreferenced, owned checkouts; uncertain crash state is named, not removed (DH-ADR-XFORGE-6..8) | x-forge-worktree.md |
| C209 | Forge registry | `x/forge` | XFORGE-3 | Provider-neutral `forge.Provider`; `Service.Register/Watch/Resolve/Latest/Refresh`; bounded shared polling only while viewed; `forge.snapshots` | x-forge-worktree.md |
| C210 | GitHub/GitLab providers | `x/forge/{github,gitlab}` | XFORGE-4 | Read status through the user's `gh`/`glab`; no harness-held token; 30 s, 8 MiB caps (DH-ADR-38) | x-forge-worktree.md |
| C211 | Change-request bindings | `x/forge/bind` | XFORGE-5 (U-K2-12) | `forge/binding` events with evidence call id; `forge.bindings` fold across resume and fork | x-forge-worktree.md |
| C212 | Forge panel | `x/forge/ui` | XFORGE-6 | Server-rendered status cards, bindings, worktree controls; no write route | x-forge-worktree.md |
| C213 | Isolated child | `delegate/subagent`, `delegate/subagent/tools` | SUBAGENT-10 (U-K1-3) | `isolation: worktree` target option; checks availability; records branch/path in `subagent/settled`; releases through C208; never merges | subagent-team.md |
| C214 | Hook runner and dialects | `x/hooks{,/dialect}` | XHOOKS-1, XHOOKS-2 | One process per hook and event, JSON on stdin; exit 0 parse, exit 2 block, other log and proceed; bounded time/output; confined unless `confine: none`; nine hook points from Claude Code/Codex files | x-hooks-mods-terminal.md |
| C215 | Automatic review | `x/autoreview` | XHOOKS-3 | Model review per tool call in `auto` permission; `autoreview/requested` before the call, `autoreview/decided` after; failure denies | x-hooks-mods-terminal.md |
| C216 | Webhook runtime | `x/webhook` | XHOOKS-4 | `Dispatch`/`Records`; verified delivery matched to a rule starts one ordinary session; `webhook.deliveries` dedup 72 h; 4 active, 60/h | x-hooks-mods-terminal.md |
| C217 | GitHub ingress | `x/webhook/github` | XHOOKS-5 | Dedicated listener; HMAC verified before parse; bad signature 401; 1 MiB body cap | x-hooks-mods-terminal.md |
| C218 | Fresh-agent loop | `x/ralph` | XHOOKS-6 | `ralph` tool on the subagent seam; 64 rounds, 4 h, one retry; complete/blocked/budget-limited | x-hooks-mods-terminal.md |
| C219 | OAR runner | `x/oar` | XHOOKS-7 | Subagent `Runner` driving an operator-installed OAR (Node) as an owned child; non-continuable; 1 h cap; reported as running outside the sandbox (DH-ADR-23) | x-hooks-mods-terminal.md, libs/botiverse-oar.md |
| C220 | Agent terminal tools | `x/termtools` | XHOOKS-8 | `terminal_open/send/read/signal/close/list`; person takeover transfers control; optional `user_terminal_list/read` off by default | x-hooks-mods-terminal.md |
| C221 | Inspector | `x/inspect` | XINSPECT-1 | Owner-only component tree (`Snapshot(root,maxNodes)` via C161) and outbound HTTP ring (`Recorder.Recent/Get/Clear`), credentials masked before storage | x-inspector-timeline.md |
| C222 | Profiles | `x/inspect/profile` | XINSPECT-2 | CPU/heap/allocs/goroutine/block/mutex/trace on a local host only; 60 s max; separate switch | x-inspector-timeline.md |
| C223 | Event reader and stats | `x/inspect`, `x/stats` | XINSPECT-3 | Event-by-event reader; `stepStats` projection (`step_stats` rows) | x-inspector-timeline.md |
| C224 | Trajectory values | `ui/work/trajectory{,/values}` | UIWORK-2, UIWORK-3 | Time/token overview; bounded live store of typed tool values (`live/evicted/not-live`), never durable | ui-work.md |
| C225 | Timeline and reports | `x/timeline` | XINSPECT-4, XINSPECT-5 | Weighted task tree (`timeline/tree` records), `Service.View/Edit/Export/Import`; reports (own switch, off) logged before the model call | x-inspector-timeline.md |
| C226 | Recall | `x/recall` | XINSPECT-6 | Five read-only tools over sessions of the same workspace; 100 results, 30 s | x-inspector-timeline.md |
| C227 | Chat import | `x/chatimport` | XINSPECT-7 | `Importer.Limits/Plan/Run` over ZIP or dir `fs.FS`; `imported_from` dedup; 1,000 sessions, 512 MiB, 256 MiB entry | x-inspector-timeline.md |
| C228 | Live share | `x/sessionshare` | XSHARE-1..XSHARE-3 | `Shares.Create/List/Stop/StopAll`; one-use invite (32 random bytes, 15 min); `share-viewer` principal bound to one session; 4 viewer routes; memory-only live state, audit in KV `session-share`; 1 h default, 24 h max, 8 concurrent | x-liveshare-webworker.md |
| C229 | Translation seam | `x/translate{,/model}` | XMISC-1 (U-K2-13) | `Service.Providers/Lookup/Translate`; provider `Prepare/Send`; `translation/request` logged before `translation/outcome`; `translations` fold | x-recommendations-misc.md |
| C230 | Web translation | `x/translate/web` | XMISC-2 | One selected paragraph to one chosen endpoint under permit `translation`; never mounted by a shipped layer (DH-ADR-36) | x-recommendations-misc.md |
| C231 | Reasoning view | `x/translate/view` | XMISC-3 | Original/translation switch; per-viewer `reasoning.view`; rendered as untrusted text | x-recommendations-misc.md |
| C232 | All-prompts title | `session/title/allprompts` | XMISC-4 | `title.Provider` `all-prompts`; `session/title` only when the normalised title changes | x-recommendations-misc.md |
| C233 | Feature guide | `x/featureguide` | XMISC-5 | Skill provider `optional-features` from `plugins.Manager.List`; no enable tool; owner enables via page or `dsh plugin enable` | x-recommendations-misc.md |
| C234 | Optional bundles | `boot/profile/bundles` | XMISC-6 | Two default-off bundles (translation, feature guide); web provider omitted; stock install sends nothing | x-recommendations-misc.md |
| C235 | Image viewer and file drag | `ui/chat` | UICHAT-9 | Lightbox on A19 byte routes; download, copy and drag-out | ui-chat.md |
| C236 | Restart preview | `ui/settingspage` | UISET-10 | `POST /settings/{entry}/preview` then `/apply` at the preview revision; unknown keys rejected | ui-settings-plugins.md |
| C237 | Six further languages | `ui/msg` (+ catalogues) | UICORE-10 | `Catalog.Register/Languages/Text/Match`; English and Chinese stay mandatory per namespace | ui-core.md |
| C238 | M5 closure checkers | `tools/harness-gate/closure` (`dhs58*.go`, `dhs59*.go`, entry) | -- | D-M5-1 entry rule (refuses stage closure, counted guarded, S58 and S59 records while DH-S-48 is open; builds and gate rows are not refused), S58 per-scenario evidence shape and the sec. 0.1 outcome vocabulary (`dropped` needs a preflight record, `open (credential policy)` only for D-M5-3 scenarios), S59 204-row table, M5 enabling table, milestone M5 record | impl.md sec. 7.2 |
| C239 | M5 e2e and scenario suites | `src/harness/test/e2e/harness-DSH-M5`, scenario files (`-tags scenario`) | -- | Gherkin gate suites per stage; the 46 S58 scenarios and the guarded batches with preflight | impl.md sec. 7.4, 7.5 |
| C240 | Known-limits pages (M5 part) | `docs/harness/limits/` pages written by `tools/harness-trace limits` (extended to the DH-S-59 K2 set), built into `website/` by `tools/hugo`; plus product surfaces | -- | 204 rows with decision, product surface and asserting test; K2 regeneration (TOOLCHAIN-10 second run); removes `plannedFeature` marks as packages land (R-11) | debt/carried-host-ui-experimental.md |
| C241 | M5 test fakes | `internal/testkit/*` | -- | The ephemeral services of TEC-2 | this document TEC-2 |
| C242 | M5 architecture rules | `tools/harness-gate/analyzers`, `testkit/layercheck` | -- | Archtest and egress-census rules of sec. 3.4 | design.md sec. 4.2 |
| C243 | Update-manifest publisher | `tools/harness-gate/publish` (new `updatemanifest.go`), `release.yml` signing job | CLI-8 (release side), DH-ADR-ELECTRONUPDATER-1 | **New publishing responsibility** (DH-S-46 does not do this today). For each channel, writes `update.json` (sec. 4.3) from the candidate's archives, plus `SHA256SUMS`. Signs both with the Ed25519 update key: detached `update.json.sig` and `SHA256SUMS.sig`. The key is held only in the protected release environment, separate from the Authenticode certificate `signtool.go` uses. Attaches the four files to the GitHub Release. The release fails closed when the key is absent, so a release never ships unsigned update metadata | libs/electron-updater.md |

### 3.4 Boundary rules (archtest-enforced, C242)

1. **Senders.** Every package that can transmit data the user did not type into a
   model request goes through a `host/sharing` permit of a kind in the existing
   13-row registry (sec. 4.1; M5 adds no row) and through `util/egress`. The census test fails when a new dialer has
   no permit kind. Only `update`'s explicit `dsh update`, a live share the user
   created and a code-host read the user configured run with the off-switch set
   (DH-ADR-27).
2. **Default-off entries.** Nothing under `internal/x/...` is mounted by `base`,
   `core`, `web`, `headless`, `sdk`, `acp`, `minimal` or `offline`; each is a row of
   `optional.yml` or an `x.*.yml` bundle (golden of the composed profile per shipped
   profile, M5-TC-56).
3. **Build-tagged vendor modules.** `llm/provider/{bedrock,vertex,azureentra}` compile
   only under their tag; no other package imports a cloud SDK; `go list -deps` of the
   default build contains none (golden).
4. **Single importers.** `chromedp` only from `testkit/browser` and `x/browsercdp`;
   `mcp-go` only from `connect/mcp/conn`; `acp-go-sdk` only from `wire/acpwire`;
   zstd only from `session/upstreamimport` and `host/listen`.
5. **No code-host writes.** `x/forge/...` registers no route and no client call that
   writes (DH-ADR-38); `gh`/`glab` argument vectors are drawn from a closed read list.
6. **Viewer principal.** The access table maps `share-viewer` to exactly
   `session.open`, `session.history`, `session.follow`, referenced attachments and
   `share.status`; every other route refuses it (DH-ADR-37, M5-TC-41 golden).
7. **One spawn helper.** Every new child (dsh child, ACP, Claude Code, Codex, OAR,
   Chrome, computer-use MCP, language server, hook command, recogniser, `gh`, `glab`,
   `git`, editor) starts through `world/subprocess`; no `os/exec` outside it.
   **`subprocess.Spec.Detach` is allowed only in `host/launch` (the existing browser
   opener, `open.go`), `host/openpath` (C179, new) and test packages
   (`world/subprocess/subprocesstest`, `testkit/scenariodriver`).** Every other M5
   start is owned (tree owner, `Registry`, stop ladder). The archtest fails on any
   other package that sets `Detach: true`.
8. **One tool pipeline.** Client tools, Python tools, plugin tools, browser, computer,
   terminal, recall, LSP and forge-binding tools are pipeline tools; nothing calls a
   tool body directly. Only `workflow` declares the job form (DH-ADR-29).
9. **No model-vendor sign-in.** No component registers a sign-in flow, callback route
   or account credential kind for a model vendor (DH-ADR-41). MCP OAuth (C191) is the
   allowed exception and its callback is under `/connect/`.
10. **Profile immutability from the model.** `plugin_manager`, `featureguide` and
    every tool reachable by the model have no path to `config.Service.Apply`
    (DH-ADR-30).

---

## 4. Data model

Durable means "in the session log or a store table, survives restart". Every new log
event goes through the one append path of the session store; every new table is a
projection or a KV namespace of `session/store/sqlite` (modernc, no extension).

### 4.1 Sender kinds and consent (extends `host/sharing`)

| Entity | Kind | Key fields | Owner | Notes |
|---|---|---|---|---|
| `sharing.Kind` registry | closed table (`sharing.table`, `Kinds()`, `Describe()`) | **13 rows today, kept as is**: `model-request`, `session-upload`, `session-log-contribution`, `model-request-extras`, `feedback`, `analytics`, `telemetry`, `update-check`, `account-notices`, `translation`, `speech-audio`, `mcp`, `web-fetch` (per-origin, `PermitTo`) | `host/sharing` (existing, `sharing.go`) | M5 **adds no row and removes none**. `model-request`, `mcp`, `web-fetch` and `account-notices` keep their production callers (`connect/web/deepseekapi`, `connect/web/httpfetch`, `connect/mcp`, `ui/settings/providers`, `boot/builtin`). Golden of the full 13-row `Senders()` order (M5-TC-07) proves nothing was dropped or reordered |
| M5 optional sender kinds | subset of the registry (no new type) | `session-upload` (C176, C182), `session-log-contribution` (C177), `feedback` (C182), `analytics` + `telemetry` (C174, C175), `update-check` (C180), `translation` (C230), `speech-audio` (C206 remote speech provider); `model-request-extras` stays as it is (no M5 sender) | M5 senders | The nine optional rows of the registry; the eight named rows get their **first production sender** in M5 (today only `human/identity` reads `session-upload`/`telemetry` state and a test hook sends `telemetry`). Each has its own setting and is off by default (DH-ADR-9 amended, -27, -32). M5's other egress uses existing rows: cloud providers C184..C186 and vendor search C170 use `model-request`; OAuth MCP C191 uses `mcp` |
| `Permit` | in-memory (existing) | kind, destination (endpoint, or the origin for `web-fetch`), context (ends with `sharing/withdrawn` or `sharing/released`), owner context | `host/sharing` | Withdrawn when the kind's setting, its endpoint or origin list, or the off-switch changes; `util/egress` gives an HTTP client only to a permit holder |
| `report.Event` | value | channel (`product`/`operational`), catalogue key, typed fields | C174 | No free text, no identity field; catalogue declared at `report.Declare` |
| `identity.InstallationID` | KV | id, created | `human/identity` | Created only by `identity.Ensure` on the first permitted record |

### 4.2 Sessions, uploads and imports

| Entity | Kind | Key fields | Owner | Notes |
|---|---|---|---|---|
| `session-upload/authorised` | durable, log-only (session-views.md sec. 6.2) | **through `seq`** (the authorised upper bound, fixed at `Preview`), consent event `seq`, destination, **rule-set fingerprint** (ordered redactor ids + versions, baseline included), **preview digest** (SHA-256 over the redacted records `0..through`; this field is added here so a restart can re-check the bytes) | C176 | The immutable consent boundary. Events `0..through` are append-only, so the source never changes. A fork's inherited authorisation is ignored |
| `session-upload/delivered` | durable, log-only | delivered-through `seq` (the watermark) | C176 | Appended only on per-batch acknowledgement; never beyond `through` |
| `session-upload/ended` | durable, log-only | reason: `completed`, `cancelled` (off-switch or setting off; never resumed), `needs-reconfirmation`, `unavailable`, `failed` (after `MaxAttempts`) | C176 | Terminal. A new upload needs a new `Preview` + `Authorise` |
| `upload` fold | fold | state (`none/authorised/delivering/ended`), through, fingerprint, digest, watermark | C176 | Restart reads it to resume |
| `logupload/accepted` | log | session, highest accepted `seq` | C177 | 2xx appends; oversized event -> `logupload/elided{seq,size}` (U-K1-11) |
| `logupload.Breaker` | in-memory | state, opened-at, reason | C177 | Opened by vendor rejection (DH-ADR-STORE-10) |
| `ImportPlan` / `ImportResult` | value | source path, format, sessions, refusals, `seq` map | C178 | Dry run returns the plan; run is one transaction per session, blobs first |
| `attachment/quarantined`, `attachment/recovered` | log | blob digest, reason, placeholder id | C167 | Placeholder is deterministic from the digest |
| `imported_from` | session metadata | `deepseek-chat/<conversation>@<updated_at>` | C227 | Dedup key; second import skips |
| `step_stats` | projection | session, turn, step, start/end/first-token, model/tool time, token buckets, attempts, tool count | C223 | Derived; rebuildable from the log |
| `timeline/tree`, `timeline/remove`, `timeline/select`, `timeline/annotation`, `timeline/reply`, `timeline/delivery`, `timeline/priority` | log | session, node id, weight, text | C225 | 500 tasks, 30 trees |
| `timeline_report` | projection | session, level, interval, body, source reports, request `seq` | C225 | Report request flushed before dispatch |
| `translation/request`, `translation/outcome` + `translations` fold | log + fold | provider, recipe, languages, fragment digest, exact text, outcome, usage | C229 | Request appended before send |
| `session/title` | log | title | C232 | Only when normalised title changes |

### 4.3 Updater

| Entity | Kind | Key fields | Owner | Notes |
|---|---|---|---|---|
| `update.json` (update manifest) | signed JSON file per channel (release asset) | `channel`, `version`, `publishedAt`, `platforms[]` of {`os`, `arch`, `file`, `size`, `sha256`}, optional fields of DH-ADR-ELECTRONUPDATER-4 | C243 writes, C180 reads | Not the textual `manifest.go` release manifest. A detached Ed25519 signature `update.json.sig` (raw 64 bytes, base64) sits beside it, and `SHA256SUMS` + `SHA256SUMS.sig` likewise. The fetch sends no installation id and no running version |
| `update.TrustRoot` | compiled-in constant | Ed25519 public key(s), key id | C180 (`internal/update/key.go`) | Pinned. The updater trusts no key named in the manifest, no server and not TLS alone. Rotation needs a release signed by the old key that carries the new one. `update.Verifier` takes the trust root as a value, so unit tests pass a test key pair from `testdata`. The guarded 50.9 candidates are built with build tag `dsh_testupdatekey` (the test public key), as `DH-E-ELECTRONUPDATER-2` specifies ("a test update key"). C243 refuses to publish a public release built with that tag |
| `update.Status` | in-memory | last verified result, available version, `RestartPending`, checked-at | C180 | Read by C181 |
| `update.Swap` | value | running path, staged path, backup path, owner check | C180 | Single-file swap. Refuses an unowned binary, a digest mismatch, a signature that fails under `TrustRoot`, or (Windows) an Authenticode publisher different from the running binary's (DH-LIB-ELECTRONUPDATER-R1). A running host keeps its image until restart |

### 4.4 Delegation, plugins, jobs

| Entity | Kind | Key fields | Owner | Notes |
|---|---|---|---|---|
| `DelegationTarget` (config) | config value | kind (`local`, `dsh`, `acp`, `claude-code`, `codex`, `oar`), program, permission mode, `isolation` (`none`/`worktree`) | `delegate/subagent` | `isolation` is target config, never a tool argument |
| `subagent/settled` | log | child session, outcome, usage, branch, worktree path | C187/C188/C213 | Usage copied from external child |
| `ClientToolDecl` | value (at `initialize`) | name, description, JSON Schema | C189/C190 | Off until accepted |
| `plugin-host/attached`, `plugin-host/detached{reason}` | log | session, plugin id, approved-copy digest | C194 | Copy in the session's run dir; source changes reported, not followed |
| `Job` (job form) | jobs registry | job id, kind `workflow`, call token, state, outcome | C196 | Token dies at settle or stop |
| `workflow/*` (four events) + `workflow.runs` | log + fold | run id, members, narration, job id | C196/C200 | Background runs carry job id |

### 4.5 Connections

| Entity | Kind | Key fields | Owner | Notes |
|---|---|---|---|---|
| `mcp.Account` | secret-store record | server, phase (`unlinked/linking/linked/expired/revoked`), token ref | C191 | Token bytes only in the secret store; never in a log or page |
| `AuthAttempt` | in-memory | state, PKCE verifier, redirect, deadline | C191 | One per server |
| `connector.State` | KV | connector id, provider kind, enabled, account phase | C192 | Skill sets from a local dir only |
| `lsp.Server` | in-memory | language, root, process, open documents, idle deadline | C193 | Restarts on crash; exits on idle |

### 4.6 Experimental entries

| Entity | Kind | Key fields | Owner | Notes |
|---|---|---|---|---|
| `worktree.ops` journal | store table | id, session, kind, state, path, branch, base commit, repository root, instance, error | C208 | Written before and after each git operation; crash recovery reads it |
| `worktree/created`, `worktree/entered` | log | session, path, branch | C208 | |
| `forge.snapshots` | store table | address, last result, fetched-at | C209 | |
| `forge/binding` + `forge.bindings` fold | log + fold | action, canonical address, evidence call id | C211 | Survives resume and fork |
| `hook/invoked`, `hook/result` | log | source, point, exit, decision, reason, duration, failure | C214 | `confine` of the source recorded |
| `autoreview/requested{call,asOf}`, `autoreview/decided{call,risk,decision,reason,failure}` | log | | C215 | |
| `webhook.deliveries` | store table | source, delivery id, rule, session, received-at | C216 | Retained 72 h, dedup key |
| `Share` | in-memory | id, session, label, created, until, state, ended | C228 | Live state never on disk |
| `session-share` audit | KV namespace | session, label, creator, created/joined/ended, reason | C228 | |
| `Exchange` ring | in-memory | method, URL (masked), status, timings, masked headers, optional body prefix | C221 | 2,000 entries, 64 MiB total |
| `speech.Transcript` | value | text, audio seconds, recognition seconds | C206 | Not persisted |

---

## 5. Interfaces

### 5.1 Go contracts (names from the area specifications)

```go
// host/telemetry/report (C174)
var Key cordis.Key[Reporter]
func Declare(channel Channel, entries ...Entry) Catalogue
type Reporter interface{ Record(ctx context.Context, key string, fields Fields) error }

// session/upload (C176) -- session-views.md sec. 6.1
type Uploads interface {
    Status() Status                                                    // off | unavailable | ready, destination, identity
    Preview(ctx context.Context, s session.ID, through event.Seq) (Preview, error) // fixes the upper bound
    Records(ctx context.Context, s session.ID, p Preview, pg Page) ([]Record, error) // the redacted records, paged
    Authorise(ctx context.Context, s session.Session, p Preview) error // p carries through, fingerprint, digest
    Cancel(ctx context.Context, s session.Session) error
}
// Preview = {Through event.Seq; RuleSet Fingerprint; Digest; Count; Bytes; First, Last time;
//            Destination; Identity; Masked summary}

// update (C180)
type Checker interface{ Check(ctx context.Context) (Status, error) } // manifest + signature only
type Updater interface{ Apply(ctx context.Context, opts ApplyOptions) (Result, error) }

// delegate/subagent (C187, C188, C213, C219)
type Runner interface {
    Start(ctx context.Context, req StartRequest) (Child, error)
}
type Child interface {
    Prompt(ctx context.Context, text string) (Outcome, error)
    Cancel(ctx context.Context) error
    Settled() <-chan Settled
}

// connect/mcp/oauth (C191)
type Accounts interface {
    Link(ctx context.Context, server string) (AuthURL string, err error)
    Complete(ctx context.Context, state, code string) error
    Unlink(ctx context.Context, server string) error   // revokes then deletes
}

// media/browser (C201) and media/computer (C202)
type browser.Provider interface{ Open(ctx context.Context, s Session, guard Guard) (Browser, error) }
type computer.Provider interface{ Apps(ctx) ([]App, error); Observe(ctx, Window) (Observation, error); Act(ctx, Window, Action) error }

// x/worktree (C208)
type Service interface {
    Create(ctx, session ID, opts CreateOptions) (Worktree, error)
    Enter(ctx, session ID, wt Worktree) error
    Exit(ctx, session ID) error
    Restore(ctx) ([]Recovered, error)  // reads worktree.ops after a crash
    ForChild(ctx, parent ID, target Target) (Worktree, error)
    Cleanup(ctx, session ID) (Report, error)
}

// x/forge (C209)
type Provider interface {
    Describe() Info; Resolve(url string) (Address, bool)
    Fetch(ctx, Address) (Snapshot, error); FindByHead(ctx, repo, branch string) ([]Address, error)
    Ready(ctx) error
}

// x/hooks (C214)
type Hooks interface{ Run(ctx context.Context, point Point, input any) (Output, error) }
type Output struct{ Exit int; Decision, Reason, Context, Notice string; Halt bool; Failure string }

// x/sessionshare (C228)
type Shares interface {
    Create(ctx, session ID, label string, until time.Time) (Share, InviteURL, error) // URL shown once
    List() []Share; Stop(id string) error; StopAll() error
}

// x/translate (C229)
type Provider interface{ Prepare(Request) (Prepared, error); Send(ctx, Prepared) (Result, error) }
```

### 5.2 HTTP routes (all under `host/routes` and its access table)

| Route | Principal | Component | Notes |
|---|---|---|---|
| `GET/POST /sessions/{id}/upload` (`preview?through=`, `records`, `authorise`, `cancel`) | owner | C176 | Preview returns `through`, fingerprint, digest and counts; `records` pages the redacted payload; `authorise` posts the whole Preview back |
| `POST /feedback/{id}/upload` | owner | C182 | Delegates to C176 |
| `GET /update/status`, `POST /update/check` | owner | C180/C181 | Check fetches manifest only |
| `POST /workspaces/{id}/open-in/{app}` | owner, local host only | C179/C183 | Absent away from the host |
| `GET /connect/mcp/{server}/callback` | owner (state-bound) | C191 | Loopback origin from `Listener.Origin()` |
| `GET /x/forge/...` (panel, refresh) | owner | C212 | Reads only |
| `POST /x/webhook/github` (own listener) | signed delivery | C217 | 401 before parse on bad HMAC |
| `GET /x/inspect/...` (tree, http, log, stats), `/x/inspect/profile/{kind}` | owner; profile local host only | C221..C223 | Credentials masked |
| `GET/POST /x/timeline/...` | owner | C225 | |
| `POST /x/share`, `DELETE /x/share/{id}`, `GET /x/share/join/{invite}` | owner; join = anyone with invite once | C228 | Join issues a `share-viewer` cookie via `host/auth Issue` |
| `session.open`, `session.history`, `session.follow`, attachments, `share.status` | owner or `share-viewer` of that session | existing + C228 | The only routes a viewer reaches |
| `POST /settings/{entry}/preview`, `/apply` | owner | C236 | Apply at preview revision |
> Route paths above are this document's working names where the area specification
> names only the operation (`session.open`, `share.status`, the settings
> `preview`/`apply` pair are verbatim). The area specification's path wins at build
> time; the access-table golden (M5-TC-41) is generated from the route table, not from
> this list.

### 5.3 Command line

| Command | Component | Behaviour |
|---|---|---|
| `dsh update [--check] [--yes]` | C180 | Names the address first; runs with the off-switch set; terminal confirmation unless `--yes`; refuses an unowned binary |
| `dsh import upstream <path> [--dry-run]` | C178 | One-way; formats 0..3 refused with a reason |
| `dsh plugin add` / `dsh plugin enable` | existing | The owner path to make a plugin or feature durable (DH-ADR-30, XMISC-5) |
| `/mcp:<server>:<prompt> [args]` | C169 | Human slash command in chat and CLI |

### 5.4 Protocols

| Protocol | Component | Shape |
|---|---|---|
| Hook protocol | C214 | One process per hook+event; one JSON object on stdin; exit 0 structured JSON on stdout, exit 2 block (stderr reason), other non-zero log and proceed; timeout 600 s (prompt 30 s, `SessionStart` 60 s), 65,536 output bytes, 4 parallel |
| GitHub webhook | C217 | GitHub's documented `X-Hub-Signature-256` (HMAC-SHA256 over the raw body), compared in constant time before any parse; `X-GitHub-Delivery` is the dedup id. The area spec fixes "verify before parse, 401 on failure"; the header choice is GitHub's, recorded here (I-4) |
| ACP (child direction) | C187 | `acpwire` client; permissions forwarded through `Ask` |
| SDK child | C187 | `sdk.Connect` JSON-RPC over stdio to a matching `dsh` |
| OAR | C219 | Owned Node child speaking OAR's runtime protocol; non-continuable |
| LSP | C193 | Content-Length framing, `initialize`, `textDocument/*` navigation |
| MCP OAuth | C191 | Authorization code + PKCE, refresh, revocation endpoint |
| CDP | C204 | `--remote-debugging-pipe`; `fetch` pause for every top-level request |
| Update manifest | C243 -> C180 | `GET <release>/update.json` and `update.json.sig` only (automatic check). `dsh update` then fetches the archive, `SHA256SUMS` and `SHA256SUMS.sig`. Verification order: signature under the compiled-in Ed25519 key, then version > running, then archive SHA-256 == manifest, then platform publisher (Windows). This is not the DH-S-46 textual release manifest |

---

## 6. End-to-end flows

Each flow names the components it crosses and the proof row that covers it.

### F1 Consented session upload (VIEW-9, HUMAN-10; M5-TC-09, 50.9 `DH-E-VIEW-4`)

```
user -> ui (session menu "Upload", or feedback "attach session") -> C176.Preview(s, through=consent seq)
C176: events 0..through -> redactor registry (baseline last) -> Preview{through, fingerprint, digest, counts}
ui pages C176.Records(p) = the exact redacted records; user clicks Authorise(p)
C176.Authorise: recompute redacted 0..through; fingerprint and digest == p? else refuse
  -> host/sharing.PermitFor(owner, kind=session-upload)   [off-switch or setting off => denied]
  -> append session-upload/authorised{through, consent seq, destination, fingerprint, digest}
  -> uploader: records (watermark, through] -> util/egress -> endpoint
  -> per acknowledged batch: append session-upload/delivered{seq}; at through -> ended{completed}
restart mid-send -> upload fold: authorised, watermark < through
  -> recompute fingerprint of the mounted redactors: differs -> ended{needs-reconfirmation}, nothing sent
  -> recompute digest of redacted 0..through (e.g. baseline now masks a different secret set):
     differs -> ended{needs-reconfirmation}, nothing sent
  -> both equal -> new permit -> resume after watermark; never past through
off-switch / setting off during send -> permit context ends -> ended{cancelled}; not resumed later
collector down -> bounded retries -> ended{failed}; user may start a new Preview
feedback (C182) -> same Preview/Records/Authorise; nothing else sends
```

### F2 Session-log contribution with elision and breaker (STORE-9; M5-TC-10, 50.9 `DH-E-STORE-4`)

```
llm request build (deepseek route) -> request-contribution registry -> C177
C177: permit(session-log-contribution)? no -> contribute nothing
      yes -> lines after highest accepted seq, bounded; oversized event -> logupload/elided
vendor 2xx -> append logupload/accepted{seq}; vendor 4xx rejection -> breaker open, stop
```

### F3 Upstream import (STORE-10; M5-TC-11 golden, 50.9 `DH-E-STORE-3`)

```
dsh import upstream <dir> --dry-run -> C178.Plan: read header -> format 4? else refusal
  -> zstd frames -> translation map -> list of sessions + refusals (no write)
dsh import upstream <dir> -> per session: copy blobs -> one tx: events with seq map
  -> session appears in list; store read path never sees the foreign format
```

### F4 Update check and `dsh update` (CLI-8, WEBAPP-10; M5-TC-12, 50.9 `DH-E-ELECTRONUPDATER-2`, `DH-E-WEBAPP-3`, 58.2 `DH-E-ELECTRONUPDATER-1`)

```
release side (C243, release.yml, protected environment holding the Ed25519 update key):
  candidate archives -> update.json + SHA256SUMS -> sign both (Ed25519) -> *.sig
  -> attach 4 files to the GitHub Release beside DH-S-46's assets; no key -> release fails
web host, update.check=on -> permit(update-check) -> GET update.json + update.json.sig (no id, no version)
  -> verify sig under compiled-in TrustRoot -> newer? update.Status{available} -> C181 notice; nothing downloaded
off-switch set -> automatic check stops; explicit commands still run (DH-ADR-27)
user: dsh update -> print address -> fetch update.json(+sig) -> verify -> confirm (unless --yes)
  -> download archive + SHA256SUMS(+sig) -> verify sig -> sha256 == manifest -> publisher check (Windows)
  -> owner check of running binary path
  -> stage -> single-file swap (backup kept) -> running host untouched -> RestartPending
tampered manifest / foreign key / digest mismatch / unowned binary -> refuse, nothing replaced
old page after host replaced by new release -> stream reconnect sees new build -> "reload"
```

### F5 Cloud credential turn (LLM-7/8/9; M5-TC-14, 58.1)

```
binary built with -tags dsh_bedrock -> component llm.bedrock registered
turn -> llm runtime -> C184: credential chain (env/profile/SSO cache) -> none? llm/missing-credential before I/O
     -> sign request (SigV4) -> shared transport -> Messages driver -> stream
Azure: token near expiry -> store lock (cross-process) -> refresh once -> continue
default binary: components absent (golden of go list -deps and of the catalogue)
```

### F6 External child (SUBAGENT-7/8; M5-TC-15, 58.7)

```
model calls subagent tool with target "codex" -> pipeline (policy, approval)
  -> C188 runner.Start via world/subprocess -> child process (owned)
  -> child asks permission -> Ask -> owner answers in browser -> forwarded
  -> child finishes -> usage copied -> subagent/settled
cancel -> stop ladder -> confirm exit -> settled{cancelled}; no process remains
target "dsh" -> C187 sdkchild: sdk.Connect -> same-home session with depth/creator
```

### F7 Model-authored plugin attached to its own session (EXT-7, BOOT-10; M5-TC-19, 52.14 `DH-E-BOOT-5`, `DH-E-EXT-3`)

```
model writes plugin dir -> calls plugin_manager.attach(path) -> pipeline
  -> C197 forwards to plugin.Service with caller's session (no config.Apply)
  -> C194.Attach: inspect manifest -> cap and capability check -> owner consent prompt
  -> copy approved bytes to session run dir -> plugin-host/attached{digest} -> start plugin fiber
another session: plugin absent; profile file byte-identical (golden)
source edited later -> reported as changed, copy keeps running
resume -> plugin-host/detached{not-restored}; headless -> refused, nothing copied
```

### F8 Background workflow stopped from the page (PTC-6, UIWORK-6; M5-TC-20, 58.5)

```
model calls workflow(background=true) -> pipeline -> C196: register Job(kind=workflow)
  -> hand call token to job -> tool call returns job id
job runs members -> each member tool call -> pipeline (policy, guards, approval)
user stops job in jobs list -> token revoked -> next call with token refused
  -> workflow/* settled{killed} -> C200 run node shows job + end state
host killed mid-job -> restart -> job reports host-exit / outcome unknown, never "running"
```

### F9 MCP account link and connections page (CONNECT-4/9, UISET-7; M5-TC-17, 52.14 `DH-E-CONNECT-3`, `DH-E-UISET-5`)

```
owner opens connections (C199) -> Link(server) -> C191: PKCE attempt -> browser to issuer
issuer -> GET /connect/mcp/{server}/callback (loopback origin) -> exchange code
  -> token -> secret store (keychain-wrapped) -> mcp.Account{linked}
tools of server appear; restart -> grant still works
Unlink -> revoke at issuer -> delete record -> account gone; token never in log/page
```

### F10 Browser use through the CDP provider (MEDIA-5, XCUA-2; M5-TC-24, 58.9)

```
model calls browser tool -> pipeline -> C201.For(session) -> provider slot (cdp)
  -> C204 launch.Find(Chrome) -> Start(pipe, private profile) via subprocess.HostKey
  -> navigate -> fetch pause -> guard: website granted? else approval -> grant one website
  -> snapshot (accessibility tree) / act -> every action logged
host killed -> next start: launch.Sweep removes stale profiles; no Chrome survives
Playwright MCP swapped in (C205) -> same tools, same conformance suite
```

### F11 Worktree enter, crash, cleanup (XFORGE-1/2, SUBAGENT-10; M5-TC-27, 54.7)

```
enter_worktree -> C208.Create: journal op{state=planned} -> git worktree add -b dsh-...
  -> journal{state=done} -> worktree/created -> Enter: session cwd moves; write roots unchanged
host killed between git and journal -> Restore: op planned + path exists -> named "uncertain", kept
session deleted -> Cleanup: only owned, clean, unreferenced -> git worktree remove; dirty -> refused + reported
isolated child (C213) -> ForChild -> branch per run -> settled{branch,path}; user tree untouched; nothing merged
```

### F12 Change-request status (XFORGE-3/4/5/6; M5-TC-28, 54.7 `DH-E-XFORGE-3`)

```
panel viewed -> C209.Watch(address) -> shared poll (30 s active / 120 s idle, backoff 10 m)
  -> C210 runs `gh pr view --json ...` via subprocess (user's sign-in) -> snapshot
binding: agent's `gh pr create` tool call settles -> C211 discovers URL in output -> forge/binding{evidence call}
panel shows state/checks/review/mergeable + link; no button writes (DH-ADR-38)
```

### F13 Hook fires and a webhook starts a session (XHOOKS-1/2/4/5; M5-TC-31..M5-TC-33, 58.12, 58.13)

```
PreToolUse -> C214: for each trusted source: spawn (confined unless confine: none)
  -> stdin JSON -> exit 2 -> block with reason -> hook/result; timeout -> onFailure (deny at gating points)
GitHub delivery -> C217 listener: HMAC check -> bad -> 401, nothing parsed
  -> good -> dedup by delivery id -> C216 rule match -> start one ordinary session (cannot widen policy)
```

### F14 Live share (XSHARE-1..3; M5-TC-41, 58.16)

```
owner: Create(session, label, 1h) -> invite token (32 bytes) -> URL shown once
viewer (2nd machine) opens URL -> join consumes invite -> host/auth Issue(share-viewer, ttl)
  -> cookie -> session.open/history/follow + attachments + share.status only
viewer requests prompt/approval/settings/files -> 403 (access table)
until reached / Stop / StopAll / feature disabled / host restart -> stream closed, audit ended{reason}
```

### F15 Translation (XMISC-1..3; M5-TC-43, 58.17)

```
reader clicks "translate" on reasoning -> C231 -> C229.Lookup(digest) hit? show
miss -> provider (model) Prepare -> append translation/request -> Send -> translation/outcome
web provider (only in an operator layer) -> permit(translation) -> one paragraph -> web.Config endpoint
  gate: endpoint = loopback fake (M5-TC-43); 58.17: real Bing / Google via tls-proxy (M5-TC-52)
  endpoint refuses / unreachable -> outcome{unavailable}; that provider's acceptance steps are dropped (D-M5-5)
```

### F16 Chat export imported twice (XINSPECT-7; M5-TC-40, 56.10 `DH-E-XINSPECT-4`)

```
import ZIP -> C227.Plan (limits) -> Run: per conversation -> new session + imported_from
import again -> same imported_from -> skipped (already-imported); continue one -> ordinary turn
```

### F17 M5 closure (S58, S59; M5-TC-47..M5-TC-55)

```
closure checker (C238): build or gate row? always allowed (D-M5-1)
  stage closure / counted guarded / S58 / S59 record: DH-S-48 closed? else refuse with blockers
S58: per scenario evidence record {scenario, preflight result, versions of external programs,
     account class (never the credential), outcome}
     outcome in {passed, fail, fail (preflight), dropped (environment unavailable: svc),
                 open (credential policy), not run (macos-return-stage)}   (sec. 0.1)
     dropped without a preflight record -> refuse; open only for D-M5-3 scenarios -> else refuse
S58 closed iff every scenario left in the exit set passed
S59: 204-row table {unit id, page, product surface, asserting test}; K2 regeneration finds every row
milestone record: M5 reached iff S58 and S59 closed; each feature enabled only on passed platforms;
                  dropped, open and macOS features written disabled into the M5 enabling table
```

---

## 7. Invariants

| Id | Invariant | Proof |
|---|---|---|
| INV-M5-1 | A fresh home sends nothing: no sender kind transmits before its setting is on; the off-switch stops all automatic senders | M5-TC-07 (recording endpoint, every profile); 58.2 `DH-E-HOST-3` |
| INV-M5-2 | An upload transmits only records `0..through` of an authorised preview, redacted under the authorised rule-set fingerprint, and their digest equals the authorised digest, including after a restart. Any change in fingerprint or digest ends the upload `needs-reconfirmation` with nothing more sent; nothing is sent before `Authorise` | M5-TC-09 |
| INV-M5-3 | `dsh update` never replaces an unowned or unverified binary; a running host keeps its image | M5-TC-12 |
| INV-M5-4 | The importer never writes a partial session and never touches the store read path | M5-TC-11 |
| INV-M5-5 | Every **owned** child process M5 starts (all except C179's detached "open in" launches) is in a `Registry` and gone after stop, cancel or host exit | M5-TC-15, -24, -27, -34; S58 process lists (detached launches excluded by pid) |
| INV-M5-6 | The default binary links no cloud vendor module and mounts no `x/` entry | M5-TC-14, M5-TC-56 goldens |
| INV-M5-7 | The model cannot change the profile: no model-reachable path to `config.Service.Apply` | M5-TC-19 (DH-T-BOOT-21/-24) |
| INV-M5-8 | Only `workflow` holds a token beyond its call, and only while its job lives | M5-TC-20 (catalogue test) |
| INV-M5-9 | No forge write: no route and no `gh`/`glab` verb outside the read list | M5-TC-28 |
| INV-M5-10 | A viewer reaches exactly the five viewer operations of one session | M5-TC-41 |
| INV-M5-11 | No model-vendor sign-in flow, callback or account credential kind exists | M5-TC-14 catalogue golden |
| INV-M5-12 | A hook without `confine: none` runs under the resolved sandbox policy | M5-TC-31 |
| INV-M5-13 | A webhook delivery is parsed only after its signature verifies; one delivery starts at most one session | M5-TC-33 |
| INV-M5-14 | Credentials never appear in the HTTP capture, a log, a page or an evidence record | M5-TC-36, M5-TC-17; S58 evidence lint |
| INV-M5-15 | A request to the model or a sender is in the log before it is sent (auto review, timeline reports, translation, vendor search) | M5-TC-05, -32, -39, -43 |
| INV-M5-16 | Worktree cleanup removes only what the harness created and is clean and unreferenced | M5-TC-27 |
| INV-M5-17 | Among M5 components only `host/openpath` starts detached processes (the existing `host/launch` browser opener is the only other production user). Each one is a catalogued application on a registered workspace path, started for the local owner, with null-device streams. It is not in a `Registry`, is not stopped by host stop or exit, and is never treated as a leak | M5-TC-08 (fake start asserts `Detach`, argv, streams), M5-TC-57 (archtest rule 7), 58.18 `DH-E-HOST-10` |

---

## Test & Environment Contract

This contract binds `implementation-plan.md` and
`e2e-scenarios.md` (siblings in this directory). **The gate host has no docker and no
pre-provisioned services.** Every row names one proof strategy (or a stated
combination) and the dependency the gate must provide. It continues M4's contract
(`docs/stories/harness-DSH-M4/architecture.md`, TEC-1..TEC-5) unchanged in its rules;
the rows below are new.

### TEC-1 Strategies

| Strategy | Meaning | Where it runs |
|---|---|---|
| `in-process` | Pure Go unit/logic test, zero external I/O: fake clock (`testkit/clock`), fake model (`testkit/model`), fake providers behind the Go seams of sec. 5.1 | `go test ./...` on both gate lanes (`tools/harness-gate/lanes/win.ps1`, `wsl.sh`) |
| `golden` | Committed snapshot under `testdata/` compared byte for byte (`internal/testkit/golden`). Used for equality and "unchanged" proofs: the profile file after `plugin_manager.attach`, the composed shipped profiles, `go list -deps` of the default build, the viewer access table, the generated TypeScript client, the sender-kind list, the importer output for a committed format-4 fixture, the S59 204-row table | both lanes |
| `service:<name>` | Needs a live backing service. **Never inline.** Either *ephemeral* (started and torn down by the test from bundled code, TEC-2) or *provided* (TEC-3: an operator or a hosted runner supplies it; a preflight proves it first and the row records `fail (preflight: <service>)`, never `skip`, when it fails) | lane, browser lane, guarded batch or S58 run |
| `lab` | Physical or OS-specific machine the gate and the hosted runners cannot provide | recorded per impl.md sec. 7.2 |

Venues: `gate` (closes a build step on both lanes), `browser-lane`
(`.github/workflows/harness-browser-lane.yml`, Chrome from the hosted image as
`DSH_BROWSER`; `browser.Require` fails, never skips; a required check for UI steps,
never a gate row), `guarded` (named batch 50.9, 52.14, 54.7, 56.10 on a scratch home,
operator-triggered, impl.md sec. 7.4), `acceptance` (S58 run, impl.md sec. 7.2:
`DSH_BIN`, `DSH_REQUIRE_SCENARIOS`, `go test -tags scenario ./test/scenario/...`).

### TEC-2 Ephemeral services (bundled; no install, no docker)

| Service | How the test provides it | Honest because |
|---|---|---|
| `service:sqlite-embedded` | `modernc.org/sqlite` v1.62.0 in-process on a `testkit/temphome` home | M5 adds tables, KV namespaces and folds only; no virtual table or loadable extension beyond the FTS5 compiled into modernc (already asserted by M4 TC-03) |
| `service:tempfs` | `t.TempDir()` homes, workspaces, plugin dirs, staged binaries | none needed |
| `service:loopback-http` | `httptest` servers from `testkit` (C241): `uploadsink` (recording upload/feedback/analytics/telemetry collector), `updatefeed` (serves `update.json`, `SHA256SUMS`, their `.sig` files and an archive, signed at test time with an Ed25519 test key pair committed under `testdata`; also a tampered and a foreign-key variant), `cloudcred` (fake STS/metadata/Entra token endpoints and a SigV4-checking fake Bedrock), fake vendor search and session-log endpoints, fake OAuth issuer (PKCE, refresh, revoke), fake translation endpoint, fake remote speech endpoint | loopback only; the egress census allows loopback |
| `service:dsh-process` | `testkit/dshbin` builds `dsh` once; `testkit/launcher` starts, kills (`procwait`) and restarts processes on one home | real binary, real store; used for restart, kill-mid-operation and sdkchild proofs |
| `service:stub-mcp` | `testkit/stubmcp` (stdio and HTTP), extended with prompt templates (C169), an OAuth-protected HTTP mode (C191), a computer-use recipe (C203) and a browser-tool recipe (C205) | built from the same `mcp-go` module as production |
| `service:stub-plugin` | `testkit/stubplugin` built from `wire/plugin/kit` | protocol v1 on both sides |
| `service:fake-ssh` | `testkit/fakessh` with the in-process helper | proves the watch stream and resync framing; real ssh is provided (`ssh-scratch-account`, M4) |
| `service:fake-soffice` | `testkit/fakesoffice` extended to answer a range render with a fixed PNG | proves range validation happens before start; real conversion is `service:libreoffice` |
| `service:stub-children` | Go test binaries in C241: `stubacp` (ACP agent from `acp-go-sdk`), `claudestandin` (existing) and a Codex stand-in speaking its JSON event stream, `oarstub` (OAR runtime protocol), `stublsp` (LSP framing, navigation, crash-on-demand), `stubhook` (reads stdin JSON, exits 0/2/other, sleeps, floods), `speechstub` (command recogniser) | prove process ownership, protocol mapping, cancel and cleanup; the real programs are provided services in S58 |
| `service:stubforge` | Fake `gh` and `glab` executables on a test `PATH` returning committed JSON for a closed verb list and failing any write verb | proves the read-only argument vectors and parsing; real code hosts are provided |
| `service:webhook-sender` | `testkit/webhooksender`: posts GitHub-shaped deliveries with a correct, a wrong and a missing HMAC to the C217 listener on loopback | HMAC is stdlib; GitHub's real delivery is provided (58.13) |
| `service:git` | the lane's `git` (M1 lanes require it) on temp repositories | C208 runs the real `git worktree` commands |
| `service:pty` | the lane's own pseudo-terminal (ConPTY on `win.ps1`, `creack/pty` on `wsl.sh`), already used by M4 C112 | C220 terminal tools run on a real terminal |
| `service:go-toolchain` | the lane's Go (`go-floor-1-27-4`) | `go list -deps` per build tag; cross builds; archtest |
| `service:repo-files` | the lane's own read-only checkout (ledger, fragments, `impl.md`, committed pages, `testdata`) | committed files only; a test that reads them is not `in-process` |
| `service:hugo-build` | `tools/hugo` (separate module outside `go.work`, pinning `github.com/gohugoio/hugo` v0.171.1 as a `tool`), always with `GOWORK=off`. M5-TC-54 runs `go -C tools/hugo tool hugo --source $R/website` (TEC-4a); the module's own `TestMain` builds the checkout's `website/` into `t.TempDir()` with warnings as errors (`-count=1`) | Hugo is a Go module fetched like any dependency; no install, no docker |

### TEC-3 Provided services (preflight first; preflight failure = `fail (preflight)`; an environment that cannot be obtained = `dropped`, D-M5-5)

| Service | Provided how | Preflight | Used by |
|---|---|---|---|
| `service:windows-host`, `service:linux-wsl` | Gate lanes (M4, `platforms-windows-wsl`) | M4 preflights | all gate rows; sandbox confinement of hooks (bwrap/Landlock on WSL) |
| `service:chromium` | `harness-browser-lane.yml` hosted image Chrome as `DSH_BROWSER`; on the S58 machine an installed stable Chrome (XCUA-2 looks for stable Chrome only) | `browser.Require` | browser-lane UI rows; C204 conformance; 58.9 |
| `service:model-route-claude-code` / `service:model-route-copilot` | Owner's signed-in client (`models-signed-in-claude-copilot`, DH-ADR-41) | one tiny completion | real-model scenarios of S58 (XHOOKS-3, XINSPECT-2/3, XMISC-1..4, BOOT-5, EXT-3, SUBAGENT-*) |
| `service:vendor-key` | **Not provided (D-M5-3).** No vendor API key is supplied; M4 D-3 is not extended | -- | 50.9 `DH-E-STORE-4`, 58.19 `DH-E-CONNECT-8`: recorded `open (credential policy)` |
| `service:vendor-upload-endpoint` | Vendor's upload endpoint + opted-in test account (DH-S-50 entry, E6) | authenticated no-op probe | 50.9 `DH-E-VIEW-4`; 58.2 `DH-E-HUMAN-5` |
| `service:recording-collector` + `service:tls-proxy` | Operator-run recording collector and TLS-intercepting proxy (E6); the proxy CA is added through `egress.Config.ExtraCACerts` | proxy CA installed, one recorded request | 58.2 `DH-E-HOST-3`, `DH-E-UISET-2`; 58.18 `DH-E-HOST-12`; 58.17 `DH-E-XMISC-2` (records the requests only; it is not the translation backend); 58.19 `DH-E-CONNECT-8` |
| `service:web-translation-endpoints` | The **real** public Bing and Google translation endpoints, set as `web.Config.BingEndpoint` / `GoogleEndpoint` in an operator configuration layer on the S58 machine (the web provider is never mounted by a shipped bundle, DH-ADR-36), reached over the internet **through** `service:tls-proxy` so each request is recorded. Neither the recording collector nor the TEC-2 `service:loopback-http` fake may stand in: they prove gate behaviour only (M5-TC-43) | per provider, one one-word translation through the proxy, answered and recorded | 58.17 `DH-E-XMISC-2`. **Failure / open state:** an endpoint that refuses, rate-limits, needs a key the run does not have, or is unreachable is recorded as provider `unavailable` with the response or error, and that provider's real-endpoint steps are recorded `dropped (environment unavailable: <provider>)` (D-M5-5), never `passed`; the other provider is still run. If neither provider answers, the whole scenario is `dropped` and the web provider stays unmounted (it is never shipped anyway, DH-ADR-36) |
| `service:published-release` | Two release candidates N and N+1 built by `release.yml` **with C243 in place** and the `dsh_testupdatekey` tag, signed with the test update key, published to a private feed (a release or static directory only the testers reach, with request logging), plus a tampered copy and a foreign-key copy. No such release exists today: DH-S-46 publishes no `update.json`. The production key is not needed for this run (Q `m5-update-key`) | fetch `update.json` + `.sig` and verify under the test key | 50.9 `DH-E-ELECTRONUPDATER-2`, `DH-E-WEBAPP-3`; 58.2 `DH-E-ELECTRONUPDATER-1` |
| `service:upstream-sessions` | Session files written by a real upstream release, incl. one format-4 and one older file (E8) | file headers read | 50.9 `DH-E-STORE-3` |
| `service:aws-account`, `service:gcp-project`, `service:azure-deployment` | **Not provided (D-M5-3)**: only the signed-in Claude Code / Copilot routes are used (`models-signed-in-claude-copilot`) | -- | 58.1: `DH-E-LLM-7`, `-8`, `-9` recorded `open (credential policy)`; LLM-7/8/9 stay behind their build tags, out of every release |
| `service:acp-agent`, `service:claude-code`, `service:codex` | Installed and signed-in by the tester (E8) | version + one answer | 58.7, 54.7 `DH-E-SUBAGENT-7` (Codex) |
| `service:oar-node` | Node 24+, released OAR, one installed native runtime (E8) | `node --version`, OAR start/stop | 58.8 |
| `service:language-servers` | `gopls` and the TypeScript language server installed in the session's world (E4) | `initialize` round trip | 58.4 `DH-E-CONNECT-4` |
| `service:mcp-confined` | Real sandbox backends + fixture MCP/LSP servers (E2) | backend status | 58.4 `DH-E-CONNECT-2` |
| `service:hosted-oauth-mcp` | Test account at a hosted OAuth MCP service, loopback host, browser (E6) | discovery document fetch | 52.14 `DH-E-CONNECT-3`, `DH-E-UISET-5` |
| `service:python-runtime` | CPython 3 with `pip` (M4) | `python -m pip --version` | M5-TC-16 dispatcher half; 58.6 |
| `service:computer-use-desktop` | Logged-in graphical desktop with Cua Driver (or another computer-use MCP) and OS permissions (E8) | driver lists apps | 58.10 |
| `service:speech-recogniser` | Operator-installed recognition program, or a chosen remote endpoint (E4/E6) | transcribe the committed probe clip | 58.11 |
| `service:github-test-repo`, `service:gitlab-test-repo` | Test repositories with `gh`/`glab` signed in by the tester (E6) | `gh auth status`, `glab auth status` | 54.7 `DH-E-XFORGE-3` |
| `service:github-delivery-repo` | A GitHub repository sending deliveries to a reachable listener (E8) | redeliver a ping | 58.13 |
| `service:host-desktop-apps` | Host machine with a registered workspace, file manager and a catalogue editor (E2) | locator finds each | 58.18 `DH-E-HOST-10`; 58.3 |
| `service:second-machine-browser` | A second person's browser on another machine reaching the host (E5) | loads the login page | 58.16, 58.3 `DH-E-UISIDE-4`, 50.9 `DH-E-WEBAPP-3` |
| `service:tmux` | Linux tmux (E4) | `tmux -V` | 58.19 `DH-E-CONTEXT-6` |
| `service:libreoffice` | Operator-installed LibreOffice (DH-ADR-20) | `soffice --version` | 58.19 `DH-E-MEDIA-6` |
| `service:vendor-chat-export` | A real export from the vendor's chat website (E8) | ZIP lists conversations | 56.10 `DH-E-XINSPECT-4` |
| macOS host | none: **out of scope (`macos-return-stage`, D-M5-2)** | -- | the macOS third of `DH-E-ELECTRONUPDATER-2`; macOS-only computer-use drivers; macOS rows of `DH-E-HOST-10`: all `not run (macos-return-stage)` |

### TEC-4 Contract rows

| TC | Acceptance area (deliverables) | Strategy | Dependency and how the gate provides it | Venue |
|---|---|---|---|---|
| M5-TC-01 | Fiber subscriptions, accessors, loader merge, mounted groups (CORDIS-6, -11, LOADER-9, -14) | in-process | `src/go` tests; the existing `src/go` suite still passes after the one tagged change | gate |
| M5-TC-02 | `str_replace_editor` (FS-8) | in-process + `service:tempfs` | temp workspace; fence/policy refusals | gate |
| M5-TC-03 | Recall, body-word mentions, quarantine (CONTEXT-10, -12, STORAGE-10) | `service:sqlite-embedded` + in-process | recorded session on a temp home; deleted blob -> placeholder; concurrent quarantine -> one event | gate |
| M5-TC-04 | Terminal location (CONTEXT-11) | in-process | fake shell-call results (pane answer, denied, inherited env only); real tmux is M5-TC-52 | gate |
| M5-TC-05 | Prompt commands, vendor search, remote watch (CONNECT-10, -11, SANDBOX-10) | `service:stub-mcp` + `service:loopback-http` + `service:fake-ssh` | stub prompts; fake search returning sourced/unsourced answers (log-before-send asserted); reconnect resync | gate |
| M5-TC-06 | Range image, TS client, plugin fiber ownership (MEDIA-7, SDK-11, EXT-9) | `service:fake-soffice` + `golden` (generated TS equals `clients/typescript`) + `service:stub-plugin` | invalid sheet refused before process start; stalled plugin gets `events/gap` | gate |
| M5-TC-07 | Sender kinds, off-switch, typed channels, usage counting (HOST-6, UICORE-9; DH-ADR-27, -32) | in-process + `golden` (full 13-row `sharing.Senders()` table, unchanged by M5: no row added, removed or reordered) + `service:loopback-http` (`uploadsink`) | fresh home in every shipped profile: zero requests; each of the eight M5 sender kinds toggled on its own; existing `model-request`, `mcp`, `web-fetch` callers unaffected; off-switch silences all but explicit `dsh update` | gate |
| M5-TC-08 | "Open in" (HOST-9, UISIDE-9 / H-20) | in-process (fake locator catalogue; fake `subprocess` starter records the `Spec`: `Detach` true, argv = locator + registered workspace path, null-device streams, no `Registry` entry) + `golden` (panel render) | real applications are M5-TC-48; the detached application is left running after host exit by design (INV-M5-17) | gate; browser-lane render |
| M5-TC-09 | Consented upload and feedback upload (VIEW-9, HUMAN-10 / H-15) | `service:sqlite-embedded` + `service:loopback-http` + `service:dsh-process` | preview digest == digest of what `uploadsink` received; no request before `Authorise`; events appended after the preview are never sent (upper bound); kill and restart resumes after the watermark only when fingerprint and digest still match; a changed redactor set, or a changed baseline secret set, after restart ends `needs-reconfirmation` with zero further requests; off-switch -> `cancelled`, not resumed (DH-T-VIEW-21, -22) | gate |
| M5-TC-10 | Session-log contribution (STORE-9, U-K1-11) | `service:loopback-http` + `service:sqlite-embedded` | fake vendor 2xx/4xx; oversized event elided; breaker opens | gate |
| M5-TC-11 | Upstream importer (STORE-10) | `golden` (committed synthetic format-4 fixture -> committed event dump) + `service:sqlite-embedded` | the fixture is built from the format description; the real upstream files are the guarded half (M5-TC-13) -- the golden is the only honest equality proof because no upstream code exists in this tree | gate |
| M5-TC-12 | Updater, page status and update-manifest publisher (CLI-8, WEBAPP-10, C243; DH-T-CLI-15, DH-T-ELECTRONUPDATER-1..4) | `service:loopback-http` (`updatefeed`) + `service:tempfs` + `service:dsh-process` + `golden` (`update.json` rendered by C243 from a fixed candidate; signature verified with the `testdata` key) | swap a copy of the built `dsh` in a temp dir; tampered manifest, foreign key, digest mismatch, unowned file refused; running host keeps its image; C243 with no key fails the publish step | gate; browser-lane render |
| M5-TC-13 | Guarded 50.9 (`DH-E-STORE-3`, `-STORE-4`, `DH-E-VIEW-4`, `DH-E-ELECTRONUPDATER-2`, `DH-E-WEBAPP-3`) | `service:upstream-sessions`, `service:vendor-upload-endpoint`, `service:published-release`, `service:second-machine-browser`, `service:windows-host`, `service:linux-wsl` | provided, preflighted; counts toward DH-S-50 closure only after DH-S-48 closes (D-M5-1); `DH-E-STORE-4` `open (credential policy)` (D-M5-3, no `service:vendor-key`); unobtainable environments `dropped` (D-M5-5); macOS third of ELECTRONUPDATER-2 `not run` (D-M5-2) | guarded |
| M5-TC-14 | Cloud providers (LLM-7, -8, -9; DH-T-LLM-17) | in-process (fake signer/token source) + `service:loopback-http` (`cloudcred`) + `golden` (`go list -deps` default build: no vendor module; catalogue: no sign-in component, INV-M5-11) + `service:go-toolchain` (tagged builds compile) | real accounts are M5-TC-47 | gate |
| M5-TC-15 | External children (SUBAGENT-7, -8) | `service:stub-children` + `service:dsh-process` | stub ACP, Claude stand-in, Codex stand-in; cancel leaves no process (`procwait`) | gate |
| M5-TC-16 | Client tools (SDK-7, PYSDK-5) | in-process (Go client tools) + `golden` (generated Python module) + `service:python-runtime` (`unittest` dispatcher test against the fake peer: `DH-T-PYSDK-14` declared tools in the handshake, decoded arguments on a worker thread, return value and exception replies, cancellation event, duplicate name rejected) | lane CPython; preflight fails the row if absent; PYSDK-5 built per D-M5-4; its real-model half is `DH-E-PYSDK-4` in M5-TC-49 | gate (Go, golden); lane (Python) |
| M5-TC-17 | MCP OAuth and connectors (CONNECT-4, -9) | `service:stub-mcp` (OAuth mode) + `service:loopback-http` (issuer) + in-process secret-store backend | token never in log/page (grep of log and render) | gate |
| M5-TC-18 | Language servers (CONNECT-5) | `service:stub-children` (`stublsp`) + `service:tempfs` | crash/restart, idle exit, non-BMP positions | gate |
| M5-TC-19 | Model-authored plugin, `plugin_manager`, creator preset (EXT-7, BOOT-10, BUNDLE-10) | `service:stub-plugin` + `service:tempfs` + `golden` (profile bytes before == after attach; creator composition) | headless refusal; detach on resume | gate |
| M5-TC-20 | Background workflow (PTC-6, UIWORK-6 / H-18) | in-process (jobs registry, catalogue test: only `workflow` declares the job form) + `service:sqlite-embedded` + `service:dsh-process` (host kill) | stopped job's token refused | gate |
| M5-TC-21 | Harness inspection (EXT-8) | in-process + `golden` (inventory of a fixed composition) | -- | gate |
| M5-TC-22 | Held-open UI closures (UISET-7 / H-16, H-17; UIWORK-6 / H-18) render | `golden` (server render) + `service:chromium` | browser-lane | browser-lane |
| M5-TC-23 | Guarded 52.14 (`DH-E-BOOT-5`, `DH-E-EXT-3`, `DH-E-CONNECT-3`, `DH-E-UISET-5`) | `service:chromium`, `service:model-route-claude-code`, `service:hosted-oauth-mcp`, scratch plugin dirs (`service:tempfs`) | provided, preflighted | guarded |
| M5-TC-24 | Browser seam and providers (MEDIA-5, XCUA-2, XCUA-3) | in-process (guard, grants with fake provider) + `service:stub-mcp` (browser recipe for C205) + `service:chromium` (C204 conformance) | the gate runs the fake-provider conformance; real Chrome conformance on browser-lane | gate; browser-lane |
| M5-TC-25 | Computer seam and Cua adapter (MEDIA-6, XCUA-1) | in-process + `service:stub-mcp` (computer recipe) | "what is missing" messages asserted; real driver is M5-TC-50 | gate |
| M5-TC-26 | Speech and dictation (XCUA-4, -5) | `service:stub-children` (`speechstub`) + `service:loopback-http` (remote, permit `speech-audio`) + `service:chromium` (fake media device flag) | draft-revision rule; never sends | gate; browser-lane |
| M5-TC-27 | Worktrees and isolated child (XFORGE-1, -2, SUBAGENT-10) | `service:git` + `service:tempfs` + `service:dsh-process` (kill mid-operation) | journal recovery; dirty tree refused | gate |
| M5-TC-28 | Forge registry, providers, bindings (XFORGE-3, -4, -5) | `service:stubforge` + in-process (fake clock polling) | write verbs fail the stub; no write route (route-table golden) | gate |
| M5-TC-29 | Forge panel (XFORGE-6) | `golden` + `service:chromium` | browser-lane | gate (golden); browser-lane |
| M5-TC-30 | Guarded 54.7 (`DH-E-XFORGE-1`, `-2`, `-4`, `DH-E-SUBAGENT-7`, `DH-E-XFORGE-3`) | `service:git` (scratch repos), `service:chromium`, `service:codex`, `service:github-test-repo`, `service:gitlab-test-repo` | provided, preflighted; requests closed and branches deleted after | guarded |
| M5-TC-31 | Hook runner and dialects (XHOOKS-1, -2) | `service:stub-children` (`stubhook`) + `service:linux-wsl` (confinement under bwrap) + in-process (nine points) | `confine: none` only for that source | gate |
| M5-TC-32 | Automatic review (XHOOKS-3) | in-process (`testkit/model`) | request logged before call; failure denies | gate |
| M5-TC-33 | Webhook runtime and GitHub ingress (XHOOKS-4, -5) | `service:webhook-sender` + `service:sqlite-embedded` | bad HMAC 401 before parse; duplicate delivery one session | gate |
| M5-TC-34 | Loop and OAR runner (XHOOKS-6, -7) | in-process (subagent seam) + `service:stub-children` (`oarstub`) | owned child, 1 h cap, no inherited context | gate |
| M5-TC-35 | Agent terminal tools (XHOOKS-8) | `service:pty` + in-process | takeover transfers control; user-terminal tools off | gate |
| M5-TC-36 | Inspector and profiles (XINSPECT-1, -2) | in-process + `service:loopback-http` + `golden` (masked capture) | profile refused when not local | gate |
| M5-TC-37 | Event reader, stats, trajectory values (XINSPECT-3, UIWORK-2, -3) | `service:sqlite-embedded` + `golden` (`step_stats` of a recorded session) | values `evicted`/`not-live` states | gate |
| M5-TC-38 | Recall (XINSPECT-6) | `service:sqlite-embedded` | only sessions of the workspace | gate |
| M5-TC-39 | Timeline and reports (XINSPECT-4, -5) | `service:sqlite-embedded` + in-process (`testkit/model`, fake clock) + `service:dsh-process` (kill/restart) | report request logged before dispatch | gate |
| M5-TC-40 | Chat import (XINSPECT-7) | `golden` (synthetic export fixture -> sessions) + `service:sqlite-embedded` | second import skips; limits refused | gate |
| M5-TC-41 | Viewer access (XSHARE-1, -3) | `golden` (access table for `share-viewer`) + `service:dsh-process` + `service:chromium` (two contexts) | every state-changing route refuses the viewer | gate; browser-lane |
| M5-TC-42 | Share lifecycle (XSHARE-2) | in-process (fake clock) + `service:dsh-process` (restart ends shares) | 8 concurrent cap; idempotent stop | gate |
| M5-TC-43 | Translation seam, web provider, reasoning view (XMISC-1, -2, -3) | `service:sqlite-embedded` + in-process (`testkit/model`) + `service:loopback-http` (recording web endpoint) | one paragraph only, under permit. The loopback fake proves the gate behaviour of the web provider (one paragraph, permit, `unavailable` on refusal); it does **not** prove `DH-E-XMISC-2`, which needs `service:web-translation-endpoints` (M5-TC-52) | gate |
| M5-TC-44 | Title, feature guide, optional bundles (XMISC-4, -5, -6) | in-process + `golden` (shipped bundles: no web provider mounted) | no model-side enable path | gate |
| M5-TC-45 | Image viewer, file drag, restart preview (UICHAT-9, UISET-10) | in-process (preview/apply revision) + `service:chromium` | browser-lane | gate; browser-lane |
| M5-TC-46 | Six languages (UICORE-10) | `golden` (catalogue key coverage per namespace) | English and Chinese mandatory | gate |
| M5-TC-47 | 58.1 cloud (`DH-E-LLM-7`, `-8`, `-9`) | none provided: `service:aws-account`, `service:gcp-project`, `service:azure-deployment` are not supplied (D-M5-3) | each scenario recorded `open (credential policy)`; removed from the DH-S-58 exit set; carried as an open ledger row; features disabled (build-tagged, unreleased). The gate half of LLM-7/8/9 is M5-TC-14 | acceptance (open) |
| M5-TC-48 | 58.2, 58.3, 58.18 senders, update check, open in, directory, file out (`DH-E-HOST-3`, `DH-E-UISET-2`, `DH-E-HUMAN-5`, `DH-E-ELECTRONUPDATER-1`, `DH-E-HOST-5`, `DH-E-UISIDE-4`, `DH-E-UICHAT-6`, `DH-E-HOST-10`, `DH-E-HOST-12`) | `service:recording-collector`, `service:tls-proxy`, `service:published-release`, `service:vendor-upload-endpoint`, `service:host-desktop-apps`, `service:second-machine-browser`, `service:chromium` | provided | acceptance |
| M5-TC-49 | 58.4..58.8 runtimes (`DH-E-CONNECT-2`, `-4`, `DH-E-PTC-6`, `DH-E-UIWORK-2`, `DH-E-PYSDK-4`, `DH-E-SUBAGENT-4`, `-5`, `DH-E-ACPSDK-2`, `DH-E-CLAUDEAGENTSDK-1`, `DH-E-CODEX-1`, `DH-E-OAR-1`, `DH-E-XHOOKS-4`) | `service:mcp-confined`, `service:language-servers`, `service:python-runtime`, `service:acp-agent`, `service:claude-code`, `service:codex`, `service:oar-node`, `service:model-route-claude-code`, `service:chromium` (PTC-6, UIWORK-2 two tabs, SUBAGENT-4/-5 approvals) | provided | acceptance |
| M5-TC-50 | 58.9..58.11 desktop automation (`DH-E-MEDIA-4`, `DH-E-XCUA-2`, `-3`, `DH-E-MEDIA-5`, `DH-E-XCUA-1`, `DH-E-XCUA-4`) | `service:chromium`, `service:oar-node` (Node for XCUA-3), `service:computer-use-desktop`, `service:speech-recogniser` | provided; a macOS-only driver is `not run` under D-2 | acceptance |
| M5-TC-51 | 58.12..58.14 hooks, delivery, terminals (`DH-E-XHOOKS-1`, `-2`, `-3`, `-5`) | `service:claude-code`, `service:codex` (hook files), `service:github-delivery-repo`, `service:model-route-claude-code` | provided | acceptance |
| M5-TC-52 | 58.15..58.19 inspector, share, translation, tmux, search, worksheet (`DH-E-XINSPECT-1..3`, `DH-E-XSHARE-1`, `-2`, `DH-E-XMISC-1..4`, `DH-E-CONTEXT-6`, `DH-E-CONNECT-8`, `DH-E-MEDIA-6`) | `service:chromium`, `service:second-machine-browser`, `service:model-route-claude-code`, `service:tls-proxy`, `service:web-translation-endpoints` (58.17 `DH-E-XMISC-2`, real Bing and Google; unreachable => provider `unavailable`, its steps `dropped`, D-M5-5), `service:tmux`, `service:libreoffice` | provided; `DH-E-CONNECT-8` `open (credential policy)` (D-M5-3: no vendor key); unobtainable environments `dropped` (D-M5-5) | acceptance |
| M5-TC-53 | S59 table: 204 unit ids vs the ledger (59.1..59.14) | in-process (pure selector `limitSet(ledgerRows, stage="DH-S-59")` over rows constructed in the test: counts 56 + 148, D-7-style additions by id) + `golden` (committed exit table equals the selection) + `service:repo-files` (`harness-trace` reads `trace/ledger.jsonl`, `trace/fragments/K2.jsonl`) | lane checkout, read-only | gate |
| M5-TC-54 | S59 second TOOLCHAIN-10 run (59.15) | Four parts, all run by the **TEC-4a recipe** against **one** temporary repository root `$R`; none claimed in-process for I/O. (a) **Generation** (`service:go-toolchain` + `service:tempfs` + `service:git` + `service:repo-files`): `harness-trace limits -repo $R` from its own module with `GOWORK=off` (the K1 set extended to the DH-S-59 K2 set) rewrites `$R/docs/harness/limits/`. (b) **Check + golden**: `harness-trace limits -repo $R -check` passes on the generated pages, and `$R/docs/harness/limits/` is byte-identical to the committed `docs/harness/limits/`. (c) **Site build** (`service:hugo-build`): the pinned Hugo builds `$R/website` into `$R/public`; `$R` holds every `website/hugo.toml` mount source (`docs`, `website`, `src/sdk/protocol/REFERENCE.md`), since `baseof.html` errors without `/reference/protocol`. (d) **Anchors**: the new `-site $R/public` option of `harness-trace limits -check` finds every K2 unit id as an anchor in the built HTML. A separate **in-process** row covers only the pure matcher `missingUnits(set, pages map[string]string)` over data built in the test | lane checkout (read-only); Hugo from the pinned `tools/hugo` module (no install) | gate |
| M5-TC-55 | S59 product surfaces (each row with a surface has a test asserting its text) | in-process (each owning package's own surface-text unit test) + `service:repo-files` (`TestCommittedExitTableIsComplete`, `TestExitTableSurfaceNamesAnExistingTest` read the exit table and the repository) + `golden` per surface | `TestPlannedFeaturesAreNotShipped` must lose each `plannedFeature` mark whose package M5 creates (R-11) | gate; `manual` observed limit per step (impl.md) |
| M5-TC-56 | Default-off composition (design.md sec. 4.2; INV-M5-6) | `golden` (composed shipped profiles: no `x/` entry, no cloud provider, no web translation) | -- | gate |
| M5-TC-57 | Architecture rules (C242; sec. 3.4) | `service:go-toolchain` (`go list -deps -json` per build tag, a subprocess) + in-process (rule evaluator over the parsed package graph built in the test, incl. rule 7's `Detach` allow-list) | lane Go toolchain | gate |
| M5-TC-58 | M5 entry and closure checker (C238) | in-process (checker function over stage records constructed in the test) + `service:repo-files` (`tools/harness-gate/closure` CLI reading committed `testdata` records and `impl.md`) | lane checkout | gate |

### TEC-4a M5-TC-54 run recipe (one repository root for generation and verification)

`tools/harness-trace` and `tools/hugo` are **separate modules outside the root
`go.work`** (`main.go`: "run it with GOWORK=off"; `go.work` uses only `src/go`,
`src/sdk`, `src/harness`), so a root `go run ./tools/...` cannot resolve them. Both are
run with `go -C <module dir>` and `GOWORK=off`. `harness-trace` defaults `-repo` to
`../..` (the live checkout, relative to the module directory), so the recipe always
passes an **absolute** `-repo $R`. `runLimits` reads `$R/docs/harness/trace` and writes
`$R/docs/harness/limits`. The same `$R` is used for every step, and the live checkout is
only read.

```
# Windows lane (lanes/win.ps1) form; lanes/wsl.sh is the same with export GOWORK=off and mktemp -d
$env:GOWORK = 'off'
$R = Join-Path ([IO.Path]::GetTempPath()) ("m5tc54-" + [guid]::NewGuid())   # service:tempfs, absolute
New-Item -ItemType Directory $R | Out-Null
git archive -o "$R\src.tar" HEAD docs website src/sdk/protocol/REFERENCE.md # service:git + service:repo-files; = every hugo.toml mount source
tar -xf "$R\src.tar" -C $R                                                  # pristine committed inputs, repository-relative paths kept
go -C tools/harness-trace run . limits -repo $R                             # (a) generate into $R/docs/harness/limits
go -C tools/harness-trace run . limits -repo $R -check                      # (b1) link check of the generated set in $R
git diff --no-index --exit-code "$R/docs/harness/limits" docs/harness/limits # (b2) golden: generated == committed
go -C tools/hugo tool hugo --source "$R/website" --destination "$R/public" --panicOnWarning --quiet  # (c)
go -C tools/harness-trace run . limits -repo $R -check -site "$R/public"    # (d) every K2 id is an anchor in built HTML
Remove-Item -Recurse -Force $R
```

- **The archived path set is exactly the Hugo mount sources** of `website/hugo.toml`
  (lines 37-48), each at its repository-relative path: `website/layouts` (source
  `layouts`), `docs` (source `../docs`, target `content`) and
  `src/sdk/protocol/REFERENCE.md` (source `../src/sdk/protocol/REFERENCE.md`, target
  `content/reference/protocol.md`). The protocol reference is mandatory:
  `website/layouts/baseof.html` lines 21-24 call `errorf "header: no page %s"` for
  `/reference/protocol`, so a tree without `$R/src/sdk/protocol/REFERENCE.md` fails
  step (c). A mount added to `hugo.toml` later must be added to this `git archive`
  list in the same commit; otherwise step (c) fails and names the missing page.
- Step (c) also enforces `website/layouts/_markup/render-link.html`: a relative link
  to a `.md` file under `docs/` that names no page is a warning, and
  `--panicOnWarning` makes it fatal. Plan documents therefore cite sibling documents
  that may not exist yet as code spans (for example
  `docs/stories/harness-DSH-M5/implementation-plan.md`), never as markdown links;
  this document follows that rule (I-10).
- Any non-zero exit fails M5-TC-54. Step (b2) failing means the committed pages are
  stale; the fix is to run step (a) with `-repo` set to the checkout and commit the
  result, never to edit pages by hand (the hand tail is kept by the generator,
  `TestHandTailSurvivesRegeneration`).
- `-site` is **new M5 work in C240**: it loads the built HTML under the given directory
  and applies the pure `missingUnits` matcher (the in-process half of M5-TC-54).
- The existing module tests still run unchanged, each in its own module:
  `go -C tools/harness-trace test -count=1 ./...` (`TestLimitPagesMatchTheSet`,
  `TestPlannedFeaturesAreNotShipped`, ...) and `go -C tools/hugo test -count=1 ./...`.
  Their root is the checkout (`../..`), which step (b2) has just proven equal to `$R`
  for the limits pages.

### TEC-5 Rules for downstream documents

1. implementation-plan.md cites an M5-TC row for every step's exit; a step whose row
   is `service:*` provided cannot close on gate evidence alone.
2. e2e-scenarios.md names, per scenario, the TEC-3 services and their preflight; a
   failed preflight of an obtained environment records `fail (preflight: <service>)`;
   an environment that cannot be obtained records `dropped (environment unavailable:
   <service>)` with that preflight record (D-M5-5); never `skip`. The only outcomes
   are those of the sec. 0.1 vocabulary.
3. No `service:*` row is satisfied by an inline literal, a mocked string or a
   hard-coded response in the test body; ephemeral services are only those of TEC-2.
4. Equality and "unchanged" claims (profile after attach, default build deps, viewer
   access table, importer output, shipped bundles) are `golden`.
5. macOS rows are recorded `not run (macos-return-stage)` and the feature stays
   disabled on macOS (M4 D-2; D-M5-2).
6. Evidence records name external program versions and the account class, never a
   credential (DH-S-58 exit evidence); the evidence lint (C238) greps for secret
   shapes.
7. A `dropped` (D-M5-5) or `open (credential policy)` (D-M5-3) scenario leaves the
   DH-S-58 exit set, its feature is listed disabled in the M5 enabling table, and it
   is never reported as passed. Only D-M5-3 scenarios may be `open`.
8. Per D-M5-1, implementation-plan.md may schedule and merge build steps and their
   `gate` rows before DH-S-48 closes, but no stage closure, counted guarded batch,
   DH-S-58 or DH-S-59 run before it.

---

## 8. Risks, open items and inconsistencies

### 8.1 Risks

| Id | Risk | Mitigation |
|---|---|---|
| R-1 | M4 is not reached (DH-S-48 open, `built-through: DH-S-11`); M5 code built now may need rework if M4's remaining stages change shared seams | D-M5-1: build and gate-test now; C238 refuses stage closures, counted guarded batches and S58/S59 while DH-S-48 is open; guarded runs made earlier are rehearsals and are re-run after DH-S-48 closes |
| R-2 | About 80 deliverables + 46 real-environment scenarios + 204 rows in one 13-point story | Implementation-plan slices by stage family (S49..S51, S52..S54, S55..S57, S58..S59); each stage closes on its own gate rows |
| R-3 | `chromedp` moves from test-only to a production importer; pipe transport with an externally started Chrome is unproven on Windows (x-cua-browser-voice.md DH-ADR-XCUA-2 tradeoff) | M5-TC-24 runs the real-Chrome conformance on the `windows-latest` browser lane before 53.4 closes; archtest rule 4 limits importers |
| R-4 | Cloud vendor modules are not yet chosen (llm.md: "none is named here") | Each recorded as a `DH-LIB-*` item at S51 before import; behind build tags; golden of default `go list -deps` |
| R-5 | Many S58 environments (OAR, computer-use desktop, second machine, GitHub delivery repo, vendor chat export) may not be obtained, so M5 may be reached with much of the later scope disabled | D-M5-5: such scenarios are `dropped` with a preflight record and their features listed disabled in the M5 enabling table; the enabling table makes the reduced scope visible |
| R-6 | OAR and Chrome run unconfined | Reported in `dsh sandbox status` and the known-limits pages (59.10, 59.12); default-off entries |
| R-7 | Eight registry kinds get their first production sender in M5, so one missing permit leaks data | Census test (rule 1) fails on any new dialer without a permit; INV-M5-1 run in every shipped profile |
| R-8 | Upstream format-4 files are not in the tree; a synthetic golden may drift from real files | Guarded 50.9 `DH-E-STORE-3` uses real files; the golden fixture is regenerated from the first real file the guarded run accepts (minus content) |
| R-9 | Owner-only real-model rule vs scenarios that name a "model key" (`DH-E-CONNECT-4`, `DH-E-BOOT-5`) | D-M5-3: run on the signed-in Claude Code / Copilot route where the scenario only needs a model; scenarios that need a cloud account or a vendor key are `open (credential policy)` |
| R-10 | The update key is unprovisioned and losing it ends updates for every installed binary (DH-ADR-ELECTRONUPDATER-1 tradeoff) | C243 fails closed without the key; the test key is tag-gated and refused for public releases; Q `m5-update-key` |
| R-11 | `tools/harness-trace/limits.go` marks P2 rows as `plannedFeature`, and `TestPlannedFeaturesAreNotShipped` fails as soon as the mark's package exists. Each M5 stage that creates such a package turns the gate red | Each stage removes the marks of the packages it creates in the same change (M5-TC-55); C238 lists the remaining marks at S59 |

### 8.2 Open items

| Id | Item | Where decided |
|---|---|---|
| O-1 | Update hosting and key. Update artifacts are GitHub Release assets (M4 D-4). DH-S-46 produces no update metadata, so C243 is new M5 work. **The owner and storage of the production Ed25519 update key are open** (electron-updater.md sec. 7 item 1; DH-ADR-ELECTRONUPDATER-1). Until it is provisioned, the gate and guarded runs use the test key and no public release carries `update.json`, so `dsh update` on public builds reports "no update source" | Q `m5-update-key`; tech-spec owner-decision table |
| O-2 | PYSDK-5 scope (impl.md sec. 9.2) | **Closed by D-M5-4**: scope as written in libs/python-sdk.md (DH-ADR-PYSDK-8); C190 |
| O-3 | Exact route paths for M5 surfaces (sec. 5.2 note) | area specifications at build time; access-table golden |
| O-4 | Unconfirmed defaults (impl.md sec. 9.1) adopted as written: client tools off until accepted; connector skill sets from a local directory only; cloud providers behind a build tag; cloud speech is a sender, no recogniser fetched; Claude Code mods not built; OAR needs Node; timeline reports have their own switch; action cards, personalised pages, badge skill dropped | tech-spec owner-decision table |
| O-5 | The M5 enabling table (counterpart of M4's) is produced by C238 at S58 close | implementation-plan |

### 8.3 Inconsistencies found

| Id | Inconsistency | Resolution here |
|---|---|---|
| I-1 | Sibling docs were absent from this worktree when written; a `tech-spec.md` exists at HEAD (M5-L-1..6, M5-Q-1..13, M5-R-*) but is being rewritten in parallel | This document anchors on impl.md and the area specs and adopts the HEAD tech-spec's lift ids. The HEAD tech-spec's strict entry rule is **superseded by D-M5-1** (m5-entry = M5-Q-2; m5-cloud-and-vendor-credentials ~ M5-Q-3); siblings should adopt D-M5-1..D-M5-5 and the sec. 0.1 outcome vocabulary |
| I-2 | `ui/settings/connections.go` exists as the H-16/H-17 seam, but ui-settings-plugins.md names a NEW package `ui/connectionspage` for UISET-7 | Both: the seam mounts the new renderer (C199); no duplicate page |
| I-3 | Scenario numbers of X5 do not follow deliverable numbers: impl.md groups `DH-E-XHOOKS-4` with OAR (58.8), `-3` as "a real GitHub delivery" (58.13), `-5` as agent terminals (58.14) | Scenario ids are taken from impl.md DH-S-58; e2e-scenarios must copy texts from x-hooks-mods-terminal.md's scenario table by id, not by deliverable number |
| I-4 | x-hooks-mods-terminal.md fixes "verify before parse, 401" but names no signature header | sec. 5.4 uses GitHub's documented `X-Hub-Signature-256`; to be confirmed in the area spec |
| I-5 | DH-S-50 names `DH-E-ELECTRONUPDATER-2` on "three operating systems" while `macos-return-stage` is in force | Windows and Linux rows run; macOS `not run (macos-return-stage)` (D-M5-2) |
| I-6 | M4 enabling table cites "M5 tech spec sec. 2.3" for M5-L-2..5; the HEAD tech-spec sec. 2.3 adds M5-L-6 and withdraws M5-L-1 | sec. 0 lists all six so the tables agree |
| I-7 | `x-forge-worktree.md` names bundles `x.worktree.yml`, `x.forge.yml`, but no `x.*.yml` exists under `boot/profile/bundles` | New files there (C234 and per entry); golden M5-TC-56 |
| I-8 | Sibling docs (absent from this worktree during iteration 2) may still use the iteration-1 wording of this document for three contracts: a closed sender-kind set, DH-S-46 as the source of signed update metadata, and a single-watermark upload resume | This document is aligned with the source: the registry has 13 kinds (sec. 4.1), the signed `update.json` is new work (C243), and uploads use the `session-upload/*` events of session-views.md sec. 6.2 (sec. 4.2). Siblings should adopt these terms |
| I-9 | session-views.md sec. 6.2 `session-upload/authorised` carries no payload digest | sec. 4.2 adds a `preview digest` field so a restart can prove the bytes did not change (INV-M5-2); the area doc should record this field |
| I-10 | Sibling plan docs `implementation-plan.md` and `e2e-scenarios.md` are absent from this branch, and `tech-spec.md` is committed at HEAD but absent from this lane's working tree; a markdown link to a missing page fails the `--panicOnWarning` site build (`website/layouts/_markup/render-link.html`), which is M5-TC-54 step (c) and `tools/hugo` `site_test.go` (the checkout build currently fails on `harness-DSH-M4/tech-spec.md` linking `../harness-DSH-M5/tech-spec.md`; the HEAD tree built by TEC-4a passes) | this document names the three siblings as code spans (header, TEC intro); sibling docs must likewise not link to a plan document that is not yet merged, and the lane must restore `tech-spec.md` before the gate (TEC-4a) |

