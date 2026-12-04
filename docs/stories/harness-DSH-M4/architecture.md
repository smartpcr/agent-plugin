# harness:DSH-M4 -- Architecture: parity on the main paths, the first public release

> **Story.** "clone deepseek harness, given context in docs\harness of this repo, and
> design and impl doc, i want you to follow impl. This story is milestone M4 of dsh
> (impl.md stages DH-S-23 to DH-S-48), following harness:DSH-M1. Its tech spec is
> docs/stories/harness-DSH-M4/tech-spec.md."
>
> **Authority.** [`docs/harness/impl.md`](../../harness/impl.md) sec. 3.3 (milestone M4),
> sec. 3.4 (runtime prerequisites, operator lifecycle), sec. 4 (P1 = 170 deliverables),
> [DH-S-23](../../harness/impl.md#dh-s-23) to [DH-S-48](../../harness/impl.md#dh-s-48),
> sec. 7.1 (environments E1 to E7), sec. 10.3 (held open H-1..H-22) and sec. 10.4
> (scenarios that span stages); [`docs/harness/design.md`](../../harness/design.md)
> sec. 4.2 (package families), 4.4 (process model and the tool endpoint), 4.5
> (concurrency), sec. 6 (security model), sec. 9.3 (still open); the area specifications
> named per component in sec. 3.3 and the library specifications named in sec. 2.2.
> Where this document and those disagree, impl.md and the area specification win and
> this document is corrected.
>
> **Sibling plan documents** (written in parallel; this document does not repeat them):
> [tech-spec.md](tech-spec.md) (requirements, decisions, environments),
> [implementation-plan.md](implementation-plan.md) (step order and commits),
> [e2e-scenarios.md](e2e-scenarios.md) (scenario texts and run schedule). None of the
> three existed when this iteration was written (I-1).
> Earlier milestones: [M1](../harness-DSH-M1/architecture.md) (C01..C30),
> [M2](../harness-DSH-M2/architecture.md) (C31..C57),
> [M3](../harness-DSH-M3/architecture.md) (C58..C86). Component ids here continue that
> numbering: **M4 adds C87 to C160**.

---

## 0. Situation report

| Item | State at the start of M4 (verified on this branch) |
|---|---|
| What M1..M3 left | One binary `dsh` (`src/harness/cmd/dsh`) with the spine (session log and SQLite store, agent driver, tool pipeline, approvals, LLM runtime), the execution world on Linux (`world/fs`, `world/subprocess`, `world/shellexec` with `bash` and `pwsh`, `world/sandbox` with `local/bwrap.go` and `local/landlock.go`), the carriers (`dsh headless`, the SDK server `wire/sdkserver` on stdio, `dsh web` with the route table, access, the SSE hub, the conversation API and the assembled chat UI under `internal/ui/*`). Model routes are the signed-in `llm/provider/claudecode` and `llm/provider/copilot` client routes plus one key route `llm/provider/deepseek` |
| What is absent | No jobs registry, schedule, goal or plan mode (`internal/delegate` holds only `subagent`); no tool endpoint, call token or `dsh tool` (`internal/cli` has no `toolcmd`); no pseudo-terminal, terminal session or Seatbelt/restricted-token backend (`world/sandbox/local/platform_other.go`, `platform_windows.go` report no backend); no SSH; no MCP, web, plugin, office, ACP or Python client; no compaction or skills (`internal/context` holds `instructions`, `request`); no keychain; `src/harness/go.mod` has no pty, SSH, keychain, MCP or OTLP module and `git grep -i fts5` finds nothing |
| What M4 adds | The 170 P1 deliverables of DH-S-23..DH-S-47 (plus 3 pulled forward: TOOLS-6, UISIDE-9 from P2; DH-D-CORDIS-10 in `src/go`): more providers, compaction, skills, jobs, the tool command line, terminals, the macOS and Windows sandboxes, SSH, subagents, schedules, goals, plan mode, workflows, MCP, web access, plugins, keychain, office documents, ACP, the Python SDK, admin commands, the full web UI, a signed release, a documentation website and the known-limits pages |
| What M4 proves | Build stages close on gate rows (in-process, golden, ephemeral services) and their guarded batches (23.14, 27.8, 27.9, 28.3, 30.8, 34.9, 35.7, 38.4, 42.8, 43.9, 46.7). Three acceptance stages run real-environment scenarios: DH-S-32 (17 scenarios, Linux, real model), DH-S-39 (44 scenarios, three OSes, external programs), DH-S-48 (40 scenarios, real browsers, the signed candidate) |
| What M4 enables | **The first signed public release** (impl.md sec. 3.3): each feature may be enabled on the platforms its scenarios passed on. Still disabled at M4: the host-status update path (`DH-E-WEBAPP-3`, S50), H-15..H-18 and H-20, the P1 parts proven only with P2 work (`DH-E-HOST-3`, `DH-E-UISET-2`, `DH-E-HUMAN-5`, `DH-E-UIWORK-2`), `isolation: worktree` (`DH-E-SUBAGENT-7`, 54.7). Vendor-account sign-in is not disabled but withdrawn by [DH-ADR-41](../../harness/design.md#dh-adr-41): model providers arrive authenticated, so there is nothing to enable |
| Entry prerequisite | M3 reached (DH-S-22 closed). **Today it is not**: the M3 story ended with "M3 reached: no" because step 22.12 (Firefox `manual`, Safari `not run`) stays open (M3 tech-spec M3-DOD-7, M3-DEC-2), and `test/harness/acceptance-index.yaml` still reads `built-through: DH-S-11` (R-01) |
| Owner decisions in force | `platforms-windows-wsl` (gate lanes Windows native and Linux under WSL), **`macos-return-stage` (macOS out of scope for the whole `dsh` story, never recorded as pass or skip)**, `models-signed-in-claude-copilot` (real-model checks only on the signed-in Claude Code or Copilot route; no API key), `go-floor-1-27-4`; DH-ADR-8 (scripts call tools through `dsh tool call`), DH-ADR-12 (several processes on one home), DH-ADR-13 (plugins from local directories only), DH-ADR-20 (operator-installed LibreOffice), DH-ADR-21 (composer island, attachments as chips), DH-ADR-29 (only `workflow` may hand its token to a job -- that form is PTC-6, P2; at M4 every token dies with its foreground hosting call), DH-ADR-34 (plan mode enforced) |
| Tension the operator must settle | Four M4 obligations collide with owner decisions or with items still open in design.md sec. 9.3: the macOS rows (Q `m4-macos-scope`), key-authenticated providers under "no API key" (Q `m4-provider-credentials`), code-signing certificates and website hosting (Q `m4-signing-hosting`), and entry while M3 is not reached (Q `m4-entry`). Sec. 8 lists them; the Test & Environment Contract states how each row behaves under each answer |

---

## 1. Scope

### 1.1 Stages and deliverables

| Stage | Theme | Deliverables built | Guarded in stage | Closes on |
|---|---|---|---|---|
| [DH-S-23](../../harness/impl.md#dh-s-23) | Providers, sessions and views at parity | LLM-4, STORAGE-4, AGENT-8, AGENT-9, SESSION-6, SESSION-7, STORE-11, SESSION-9, VIEW-6, VIEW-7, VIEW-8, STORAGE-9, UTIL-9, UTIL-10, UTIL-11; closes H-2, H-3, H-5 (SDK-4, API-5) | 23.14 `DH-E-STORAGE-2` | Gate rows TC-01..TC-04; 23.14 |
| [DH-S-24](../../harness/impl.md#dh-s-24) | File features, task list, loop reminders | FS-5, FS-7, FS-10, FS-9, TOOLS-7, TOOLS-8 | none (`DH-E-FS-4` runs in 27.8) | TC-05, TC-06 |
| [DH-S-25](../../harness/impl.md#dh-s-25) | Context under pressure, skills | CONTEXT-3..CONTEXT-9 (CONTEXT-8 held open H-11, H-12); closes H-6 | none | TC-07, TC-08 |
| [DH-S-26](../../harness/impl.md#dh-s-26) | Jobs registry, tool command line | JOBS-1, JOBS-2, JOBS-3, TOOLS-4, CLI-6, PTC-1 | none | TC-09, TC-10 |
| [DH-S-27](../../harness/impl.md#dh-s-27) | Terminals, persistent shells, macOS and Windows sandboxes | EXEC-5, EXEC-6, EXEC-7, EXEC-10, SANDBOX-5, SANDBOX-6, SANDBOX-7 | 27.8 `DH-E-FS-4`, `DH-E-CLI-1`, `DH-E-CLI-2`, `DH-E-VIEW-2`; 27.9 `DH-E-SANDBOX-4` | TC-11..TC-13; 27.8, 27.9 |
| [DH-S-28](../../harness/impl.md#dh-s-28) | The remote world over SSH | SANDBOX-8, SANDBOX-9 | 28.3 `DH-E-SANDBOX-6`, `DH-E-FS-5`, `DH-E-STORAGE-4` | TC-14; 28.3 |
| [DH-S-29](../../harness/impl.md#dh-s-29) | Subagents and teams | SUBAGENT-2, -3, -4, -5, -6, -9; closes H-10 (UTIL-7); the M1-deferred `DH-T-SUBAGENT-3`, `-4`, `-14` | none | TC-15 |
| [DH-S-30](../../harness/impl.md#dh-s-30) | Schedules, goals, plan mode | JOBS-4..JOBS-9; closes H-1, H-4 (SDK-4, SDK-5) | 30.8 `DH-E-JOBS-2` | TC-16; 30.8 |
| [DH-S-31](../../harness/impl.md#dh-s-31) | Workflows | PTC-2, PTC-3, PTC-4, PTC-5 | none | TC-17 |
| [DH-S-32](../../harness/impl.md#dh-s-32) | Acceptance of the core at parity (Linux) | none | -- | 17 scenarios (TC-40..TC-43) |
| [DH-S-33](../../harness/impl.md#dh-s-33) | MCP servers and web access | CONNECT-1, CONNECT-2, TOOLS-6 (P2, pulled forward), CONNECT-3, CONNECT-6, CONNECT-7 | none | TC-18, TC-19 |
| [DH-S-34](../../harness/impl.md#dh-s-34) | Plugin processes | EXT-1..EXT-6, BOOT-9; closes H-9 (HOST-10), H-12 (CONTEXT-8) | 34.9 `DH-E-BOOT-3` | TC-20; 34.9 |
| [DH-S-35](../../harness/impl.md#dh-s-35) | Keychain, vendor services | HUMAN-8, HUMAN-9, LLM-5, CONNECT-8, HOST-5, HUMAN-10 (held open H-15) | 35.7 `DH-E-STORE-5`, `DH-E-HUMAN-3`, `DH-E-LLM-6` | TC-21, TC-22; 35.7 |
| [DH-S-36](../../harness/impl.md#dh-s-36) | Office documents | MEDIA-1..MEDIA-4; closes H-11 (CONTEXT-8) | none | TC-23 |
| [DH-S-37](../../harness/impl.md#dh-s-37) | ACP, Python SDK, protocol reference | SDK-9, SDK-10, PYSDK-1..PYSDK-4, BUNDLE-9, BUNDLE-8 | none | TC-24, TC-25 |
| [DH-S-38](../../harness/impl.md#dh-s-38) | Admin commands, cleanup watchdog | CORDIS-10 (`src/go`), BOOT-8, CLI-7 | 38.4 `DH-E-CLI-4` | TC-26; 38.4 |
| [DH-S-39](../../harness/impl.md#dh-s-39) | Acceptance of parity on real platforms and with external programs | none | -- | 44 scenarios (TC-44..TC-52) |
| [DH-S-40](../../harness/impl.md#dh-s-40) | UI services | API-7, API-8, API-9, UICORE-8, UIKIT-6, UIKIT-7, UIKIT-8, UTIL-12, API-10 | none | TC-27, TC-28 |
| [DH-S-41](../../harness/impl.md#dh-s-41) | Chat and conversation at parity | UICHAT-2, -3, -5, -4, -7, -8, UICONV-5, -7, -8; closes H-8 (UICONV-1) | none | TC-29, TC-30 |
| [DH-S-42](../../harness/impl.md#dh-s-42) | Sidebar, side panel, files, previews, terminals | UISIDE-2..UISIDE-7, UISIDE-9 (P2, pulled forward; held open H-20) | 42.8 `DH-E-UISIDE-1`, `DH-E-UIKIT-4` | TC-31; 42.8 |
| [DH-S-43](../../harness/impl.md#dh-s-43) | Settings, providers, plugins, permissions, skills pages | UISET-1, -2 (closes H-22), -3, -4, -6, -7 (held open H-16, H-17), -8, -9 | 43.9 `DH-E-UISET-1`, `DH-E-STORAGE-5`, `DH-E-UISET-4`, `DH-E-UISET-3` | TC-32; 43.9 |
| [DH-S-44](../../harness/impl.md#dh-s-44) | Work views | UIWORK-1, -4, -5, -6 (held open H-18), -7, -8, -9, -10 | none | TC-33 |
| [DH-S-45](../../harness/impl.md#dh-s-45) | The web product at parity | WEBAPP-3, -4, -5, -7, -8 | none | TC-34, TC-35 |
| [DH-S-46](../../harness/impl.md#dh-s-46) | Website, signed release, operator lifecycle | TOOLCHAIN-7, -8, -9, -6, ELECTRONBUILDER-1 (46.5 macOS, 46.6 Windows) | 46.7 `DH-E-ELECTRONBUILDER-2` | TC-36, TC-37; 46.7 |
| [DH-S-47](../../harness/impl.md#dh-s-47) | Known limits of the core areas | TOOLCHAIN-10 (177 carried rows: 44 platform limits, 133 scope boundaries) | none | TC-38 |
| [DH-S-48](../../harness/impl.md#dh-s-48) | Acceptance of the UI at parity and of the release candidate | none | -- | 40 scenarios (TC-53..TC-58) |

The milestone is reached only when DH-S-48 is closed, which needs DH-S-39, DH-S-46
and DH-S-47 (impl.md sec. 3.3). This architecture does **not** claim M4 reached while
any row of the contract whose venue is `acceptance` is `out of scope`, `manual` or
open (sec. 8, R-02..R-05).

### 1.2 Held open: closed in M4, opened in M4, still open at M4

| Id | Deliverable | Waits for | Built in | Closing step | Effect on this architecture |
|---|---|---|---|---|---|
| H-1 | SDK-4 | JOBS-5 | S15 | **30.7** | C126 (schedule delivery) calls the session-activation hook of `wire/sdkserver` |
| H-2, H-3 | SDK-4 | LLM-4, STORAGE-4 | S15 | **23.13** | `wire/sdkserver` validates a route by exact id against C87's catalogue and admits inline images through C88 |
| H-4 | SDK-5 | JOBS-8 | S15 | **30.7** | Run results carry the goal stop reason from C127 |
| H-5 | API-5 | LLM-4 | S19 | **23.13** | `host/conversation` and `PUT /sessions/{sid}/model` read the full catalogue (C87) |
| H-6 | API-5 | CONTEXT-9 | S19 | **25.8** | `completions/skill` answers from the skill catalogue (C107) |
| H-8 | UICONV-1 | UICHAT-5 | S21 | **41.10** | `ui/transcript` draws sent user text through C152 |
| H-9 | HOST-10 | EXT-4 | S20 | **34.8** | `host/inventory` lists plugin processes from C134 |
| H-10 | UTIL-7 | SUBAGENT-2 | S16 | **29.7** | `llm/replay` reads lineage (C121) to replay sessions with children |
| H-11 | CONTEXT-8 | MEDIA-4 | S25 | **36.5** | Office skill text names C142's tools |
| H-12 | CONTEXT-8 | EXT-5 | S25 | **34.8** | Plugin-provided skills merge into C106 |
| H-22 | UIKIT-3 | UISET-2 | S20 | **43.2** | Appearance controls appear in the General section (C155) |
| H-15 | HUMAN-10 | VIEW-9 (P2) | **S35** | 50.8 (M5) | Feedback (C141) saves locally with no session upload attached |
| H-16, H-17 | UISET-7 | CONNECT-4, CONNECT-9 (P2) | **S43** | 52.13 (M5) | Connections page (C155) without account linking and connectors |
| H-18 | UIWORK-6 | PTC-6 (P2) | **S44** | 52.13 (M5) | Workflow node (C156) without the background-run job id |
| H-20 | UISIDE-9 | HOST-9 (P2) | **S42** | 50.8 (M5) | Session panel (C154) without "open in" |

At M4 exactly H-15..H-18 and H-20 remain (impl.md sec. 10.3): HUMAN-10, UISET-7,
UIWORK-6 and the pulled-forward UISIDE-9 are **built, not done**, and their waiting part
is unreachable in the M4 binary (sec. 7, INV-14).

### 1.3 Out of scope

- Every P2 deliverable (DH-S-49..DH-S-59), except the two pulled forward
  (TOOLS-6 in 33.3, UISIDE-9 in 42.7). In particular: `isolation: worktree`
  (SUBAGENT-10), SDK children and external runtimes (SUBAGENT-7/-8, S52), the
  background workflow form (PTC-6), a model-attached plugin (BOOT-10), language
  servers, connectors and protected-MCP account linking (CONNECT-4, -5, -9),
  `dsh update` (CLI-8), uploads and analytics (S50), cloud-platform model credentials (S51).
- Scenarios authored in M4 whose run is placed later by impl.md sec. 7.5:
  `DH-E-SUBAGENT-2` and `DH-E-CONNECT-2` (S58), `DH-E-SUBAGENT-7` (54.7),
  `DH-E-CONNECT-3`, `DH-E-EXT-3`, `DH-E-UISET-5` (52.14), `DH-E-HUMAN-4` (withdrawn by
  [DH-ADR-41](../../harness/design.md#dh-adr-41); never run),
  `DH-E-WEBAPP-3` (50.9), `DH-E-UISET-2`, `DH-E-UIWORK-2`, `DH-E-UISIDE-4` (S58).
- A plugin registry (DH-ADR-13), bundled office software (DH-ADR-20), a desktop
  application (DH-ADR-18), an embedded script interpreter (DH-ADR-8).
- **macOS as an executed platform**, by `macos-return-stage`, unless the operator
  answers Q `m4-macos-scope` otherwise. The macOS code paths (Seatbelt backend C116, the
  darwin pseudo-terminal, notarisation step 46.5) are still built and cross-compiled,
  because impl.md schedules them and the release must carry a darwin binary only if the
  operator says so; their scenarios are recorded "out of scope (macos-return-stage)",
  never pass and never skip (sec. 8, R-02).

---

## 2. Starting point in the repository

### 2.1 Existing packages M4 extends

Names are taken from the tree at the start of the story (`src/harness/internal/...`).

| Existing package | State today | What M4 does with it |
|---|---|---|
| `llm` (`runtime.go`, `routes.go`, `retry.go`, `stream.go`), `llm/provider/{claudecode,copilot,clientroute,deepseek}`, `llm/replay`, `llm/meter`, `llm/wire`, `llm/vocab` | One runtime with a route table; two signed-in client routes and the DeepSeek key route | C87 adds three key-authenticated drivers on the remaining wire protocols, keyed routes and the catalogue; C138 brings the vendor driver (`deepseek`) to parity. `llm/replay` gains lineage (H-10) |
| `storage/{attachments,blob,kv,settings,spill,workspace,home}` | Attachment and blob store, spill files, settings layers, workspace registry | C88 adds image admission; C95 retention walks every reference kind; C155 (UISET-1) edits settings through `storage/settings` |
| `session/{store,event,query,views,checkpoint,scope,surface,title,workdir}` | Append-only log, SQLite store with leases (`store/store.go`, `persisted.go`), views and follow | C90..C94 add fork and rewrite, the log-only request table, search, model listing, export |
| `agent` (`agent.go`, `registry.go`, `inbox.go`, `decisions.go`), `agent/driver` | Driver, registry, inbox, `StreamFrame` (M3 C65) | C89 default model and standing agents; plan-mode guard hook (C128); goal rounds (C127) are inbox messages, never a second driver |
| `tools` (`pipeline.go`, `service.go`, `decl.go`, `isolate.go`), `tools/core`, `tools/prompt`, `tools/items` | One guarded pipeline, scheduler with resource keys, deadlines, prompt sections | C109 adds the tool endpoint and call tokens as a new entry into the same pipeline; C100 the task list; C99 loop reminders; C131 on-demand disclosure |
| `world/subprocess`, `world/shellexec/{bash,pwsh,env,tools}`, `world/sandbox/{launch,local,policy}`, `world/fs` | The one spawn helper, owners and kill, Linux bwrap and Landlock, policy resolver, file tools | C112..C115 add pty, screen, terminal sessions and persistent shells; C116/C117 add the Seatbelt and restricted-token backends behind the existing backend seat; C119/C120 add the SSH world as a provider of the same seams |
| `delegate/subagent` (`manager.go`, `subagent.go`) | The delegation seam of M1 (SUBAGENT-1) with three deferred tests | C121..C125 add lineage, limits, in-process children, messaging, tools, the team board |
| `context/{instructions,request}` | Instruction discovery and the request pipeline | C101..C107 add the clock, mentions, compaction, pruning, `/compact`, skills and the skill tool |
| `human/{approval,command,permission,question,secret}` | Approvals, grants, questions, the owner-only secret file | C136 puts a keychain key in front of `human/secret`; C137 installation identity; C141 feedback |
| `host/{web,access,stream,conversation,routes/sessions,routes/workspaces,inventory,listen,auth,launch}` | The M3 host plane | C150 adds the jobs/settings, terminal and files routes, the WebSocket and principal policies; `host/inventory` lists plugins (H-9) |
| `ui/*` (M3 C66..C84) | Chat, transcript, tool cards, interactions, nav, kit, theme | C151..C157 add the island composer, completion, pickers, side panel, previews, settings, work views, first run |
| `wire/{stdio,sdkserver,protoschema}` | The SDK server and the schema of `src/sdk/protocol` | C143 adds `acpwire`/`acpserver`; C144 the protocol reference and TypeScript client; `wire/plugin` (C133, C134) is the plugin protocol host |
| `boot/{profile,agentpreset,config,launch,catalog}`; bundles `acp.yml`, `minimal.yml` (both `[]` today), `admin.yml`, `web.yml` | Profiles and presets; `acp` and `minimal` layers are empty placeholders | C146 fills `acp`, `sdk-minimal` and the script/minimal presets; C135 adds `boot/plugins`; C148 adds the cleanup watchdog |
| `cli/{cmdline,headless,hostclient,lifecycle,output}` | The command tree with `web`, `headless`, the admin tree of S16 | C110 adds `cli/toolcmd` (`dsh tool call|list|describe`); C149 completes the admin surface |
| `src/go` (`cordis`, `loader`, `timer`) | The framework with the M1 changes | C147 adds the cleanup observer (CORDIS-10) |
| `testkit/{model,dshbin,launcher,temphome,golden,faultserver,egresstest,scenario,scenarios,web,browser}` | Test kit and the browser lane | Gains the stub MCP server, stub plugin, loopback SSH server, OTLP sink and fake LibreOffice of sec. "Test & Environment Contract" |
| `test/harness/acceptance-index.yaml`; `tools/harness-gate`; `tools/goreleaser`; `.github/workflows/release.yml` | Index with entries under DH-S-23, -27, -32, -35, -39, -48; gate lanes `win.ps1`, `wsl.sh`; release rehearsal | C160 adds every M4 entry and raises `built-through` only as records close; the release workflow becomes the signed pipeline (C159); the website and catalogues are C158 |

### 2.2 Modules M4 adds to `src/harness/go.mod`

Each addition carries the go.mod comment convention (purpose, deciding specification,
licence) and is pinned in the step that first imports it. Choices are the library
specifications' (sec. 3.3 names the spec per component). Two of them carry the
design.md sec. 9.3 fact **F-3 (builds without cgo)**, proven by a `CGO_ENABLED=0`
cross-build gate row (TC-39) on `linux/amd64`, `linux/arm64`, `windows/amd64` and
`darwin/arm64`.

| Module (from the library specification) | Purpose | Used by | Fact to prove |
|---|---|---|---|
| `github.com/creack/pty` v1.1.24 (POSIX) plus own ConPTY code on `golang.org/x/sys/windows` ([libs/node-pty.md](../../harness/libs/node-pty.md)) | Pseudo-terminal | C112 | F-3 |
| `github.com/zalando/go-keyring` v0.2.8 (`DH-LIB-HUMANKEYRING`) | OS keychain | C136 | F-3 (checked by reading only) |
| `github.com/hashicorp/yamux` v0.1.2 (`DH-LIB-SANDBOXMUX`, MPL-2.0; `xtaci/smux` is the verified alternative); the SSH transport is the operator's OpenSSH client, **not** `golang.org/x/crypto/ssh` (sandbox-ssh.md sec. 11) | Stream multiplexer over one `ssh` process | C119 | licence an unconfirmed default (impl.md sec. 9.1) |
| `github.com/mark3labs/mcp-go` ([libs/modelcontextprotocol.md](../../harness/libs/modelcontextprotocol.md)) | MCP client and stub server | C130 (sole importer `internal/connect/mcp/conn`) | one importer (archtest) |
| `github.com/coder/acp-go-sdk` | ACP agent role | C143 (sole importer `internal/wire/acpwire`) | one importer (archtest) |
| `github.com/coder/websocket` ([libs/ws.md](../../harness/libs/ws.md)) | Terminal socket | C150 (sole importer `internal/host/wsconn`) | one importer (archtest) |
| none: own OTLP/HTTP JSON exporter on the standard library ([libs/opentelemetry.md](../../harness/libs/opentelemetry.md)) | Log export | C140 | no default destination (impl.md sec. 9.1) |
| Hugo (`github.com/gohugoio/hugo`, build-test-toolchain.md) | Documentation website | C158 (tools module, never linked into `dsh`) | not in `dsh`'s `go list -deps` |

Browser-side, vendored under `internal/ui/vendor` with the M3 hash discipline: the Lexical
family (`lexical`, `@lexical/plain-text`, `@lexical/history`, `@lexical/text`,
`@lexical/utils`, MIT, [libs/lexical.md](../../harness/libs/lexical.md)) for the composer
island, and `@xterm/xterm` 6.0.0 with `@xterm/addon-fit` 0.11.0 (MIT,
[libs/xtermxterm.md](../../harness/libs/xtermxterm.md)) for the terminal island. The session
search uses stock **FTS5** (session-views.md: "Search prepares CJK text in Go over stock
FTS5"), which the bundled `modernc.org/sqlite` v1.62.0 compiles in; TC-03 proves it on
both lanes, so `service:sqlite-embedded` stays honest for search (no extension to load).

---

## 3. Components

### 3.1 Package map (new and extended packages, `src/harness/internal/...`)

```
cmd/dsh  (one binary; tool-endpoint client; `dsh ssh install`; `dsh sandbox prepare|status|cleanup`)
 |
 +-- cli/ ---------- toolcmd (NEW, C110)  admin tree (C149)  headless  hostclient
 |
 +-- host/ --------- routes/{jobs,settings,terminals,files} (NEW, C150)  userterm  wsconn  wsfiles
 |                   telemetry/otlplog (NEW, C140)  inventory (H-9)  access (policies, C150)
 |
 +-- wire/ --------- sdkserver (H-1..H-4)  acpwire acpserver (NEW, C143)  protoschema (C144)
 |                   plugin/{manifest,proto,kit,host,entry} (NEW, C133 C134)
 |
 +-- delegate/ ----- jobs jobs/local jobs/tools steer (NEW, C108)
 |                   subagent subagent/local subagent/tools team (C121..C125)
 |                   schedule schedule/tools authority (NEW, C126)  goal goal/rounds (NEW, C127)
 |                   plan (NEW, C128)  workflow workflow/engine workflow/tools (NEW, C129)
 |
 +-- program (NEW, C111: script-call preset switch, script limits)
 |
 +-- connect/ ------ mcp mcp/conn mcp/fleet mcp/resources (NEW, C130)
 |                   web web/tools web/guard web/httpfetch (NEW, C132)  web/deepseekapi (NEW, C139)
 |
 +-- media/office/{core,soffice,raster,tools} (NEW, C142)
 |
 +-- context/ ------ clock fileref sessionref compact compact/{basic,prune,imageoffload,command,recall}
 |                   skill skill/{fsprovider,office,tool} (NEW, C101..C107)
 |
 +-- agent  tools tools/endpoint (NEW, C109)  tools/items
 |
 +-- world/ -------- proc (NEW, C112 pty)  terminal terminal/screen terminal/shellpty (NEW, C113 C114)
 |                   shellexec/tools (C115)  sandbox/local (+darwin C116, +windows C117)
 |                   sandbox/winacl (NEW, C117)  ssh ssh/helper (NEW, C119 C120)  fs (C97 C98)
 |
 +-- human/ -------- secret/keychain (NEW, C136)  identity (NEW, C137)  feedback (NEW, C141)
 |                   authz, account: removed by 35.8 (DH-ADR-41)
 |
 +-- session/ ------ store (C91)  search (NEW, C92)  query/tools (C93)  transcript (NEW, C94)
 +-- storage/ ------ attachments (C88)  retention (C95)
 +-- llm/ ---------- provider/<wire> keyed drivers (C87)  provider/deepseek (C138)  replay (H-10)
 +-- boot/ --------- plugins plugins/tool (NEW, C135)  profile/bundles {acp,minimal,script}.yml (C146)
 +-- ui/ ----------- island kit, composer, sidepanel, settings pages, work views (C151..C157)
 +-- util/ --------- proxy, egress census, caltime/recur (C96)  pick-list filter (UTIL-12, C151)

src/go/cordis  (C147 cleanup observer)        src/sdk  (C144 TS client; C145 Python package)
src/harness/tools/{catalog,site}  (C158)      tools/goreleaser + .github/workflows/release.yml (C159)
```

"NEW" means the directory does not exist on this branch. Names come from the area
specification's "Components and files" line; where a line says nothing, the package is
named after its deliverable and marked *proposed* in sec. 3.3 so the area author can
correct it before the step starts.

### 3.2 Process picture

```
  person (browser) ----HTTPS/SSE/WS----+
  ACP client (editor) --stdio ACP--+   |          dsh web / dsh headless / dsh --acp
  Python or TS client --stdio SDK--+   |       +------------------------------------------+
                                   v   v       |  carriers: host routes | sdkserver | acp   |
                                +--------------+-------------------------------------------+
                                | agent driver (one per session)  <-- inbox: goal rounds,  |
                                |   context pipeline: clock, mentions, compaction, skills   |
                                |   plan guard, loop reminders                              |
                                +------+-------------------+-------------------+------------+
                                       |                   |                   |
                                tool pipeline (one)   jobs registry      LLM runtime
                                 ^   |    |   |       schedules, goals    key + signed-in
       dsh tool call --token-->  |   |    |   |       workflows, kids     routes, catalogue
       (scripts in a shell) endpoint |    |   |
                                     |    |   +--> MCP fleet --stdio/http--> MCP servers
                                     |    +------> plugin host --stdio----> plugin processes
                                     +-----------> world: local | ssh(yamux over OpenSSH)
                                                    fs, proc/pty, terminals, sandbox backends
                                                    (bwrap/Landlock, Seatbelt, restricted token)
                                                    office (soffice child)
   home (one per user, many processes): SQLite store + logs, blobs, settings, keychain items
```

Every process on a home shares the store; a session is driven by its lease holder only.
A process that does not hold a session hands the holder a *log-only change* (C91);
schedules are claimed per occurrence and sent only by a process that can write the target (C126, DH-ADR-JOBS-7).

### 3.3 Component table

| Id | Component | Package(s) | Deliverables | Responsibility (one line) | Spec |
|---|---|---|---|---|---|
| C87 | Keyed providers and catalogue | `llm/provider/<wire>` (*proposed* per wire), `llm` | LLM-4 | Key-authenticated drivers on the remaining wire protocols; catalogue with window, image budget and price; exact-id route validation (H-2, H-5) | llm.md |
| C88 | Image admission | `storage/attachments` | STORAGE-4 | Admit, downscale and reference inline images once; sole decoder of untrusted images (H-3) | storage.md |
| C89 | Default model and standing agents | `agent` | AGENT-8, AGENT-9 | Resolve the default route per session; agents that outlive a turn | agent-loop.md |
| C90 | Fork and rewrite | `session/store`, `session/event` | SESSION-6, SESSION-7 | Fork from a stored prefix; typed node rewrites (used by C103/C104) | core-session.md |
| C91 | Log-only hand-off | `session/store` | STORE-11, SESSION-9 | Non-holder writes a log-only change into a request table; the holder applies it once | session-store.md |
| C92 | Full-text search | `session/search`, `session/query` | VIEW-6 | `search_docs` + `event_fts` (stock FTS5), CJK prepared in Go, ranked and literal modes, keyset paging | session-views.md |
| C93 | Model listing tools | `session/query/tools` | VIEW-7 | `list_workspace`, `list_session` tools | session-views.md |
| C94 | Export | `session/transcript` | VIEW-8 | `WriteArchive`, `WriteTranscript`, quote recognition | session-views.md |
| C95 | Retention | `storage` (*proposed* `storage/retention`), `util/retain` | STORAGE-9 | Walk every reference kind before a blob or spill is removed | storage.md |
| C96 | Network and time utilities | `util/egress`, `util/caltime`, `util/recur` | UTIL-9, UTIL-10, UTIL-11 | OS-settings proxy; census of every package that can dial; one meaning for instants and rules | util-test-support.md |
| C97 | File features | `world/fs` | FS-5, FS-7, FS-10 | Read-before-edit; `read_image`; `present` | filesystem.md |
| C98 | Changed files via Git | `world/fs` (*proposed* `world/fs/changes`) | FS-9 | Changed-file list from the `git` binary | filesystem.md |
| C99 | Loop reminders | `tools` | TOOLS-7 | Detect repeated calls; inject a reminder | tools.md |
| C100 | Task list | `tools/items` | TOOLS-8 | Model-owned task list as a fold | tools.md |
| C101 | Clock | `context/clock` | CONTEXT-3 | Time and zone in context | context-compaction-skill.md |
| C102 | Mentions | `context/fileref`, `context/sessionref` | CONTEXT-4 | File and session mentions resolved under the caller's principal | same |
| C103 | Compaction | `context/compact`, `compact/basic`, `compact/recall` | CONTEXT-5 | Summarise when the window is near; `AppendGroup` over drafts | same |
| C104 | Pruning | `context/compact/prune`, `imageoffload` | CONTEXT-6 | Replace oversized nodes; offload images | same |
| C105 | `/compact` | `context/compact/command` | CONTEXT-7 | Command over the HUMAN-6 registry (UI, SDK, CLI) | same |
| C106 | Skills | `context/skill`, `skill/fsprovider`, `skill/office` | CONTEXT-8 (held H-11, H-12 until 36.5, 34.8) | Discover and merge skills from files and plugins | same |
| C107 | Skill catalogue tool | `context/skill/tool` | CONTEXT-9 (H-6) | Skill tool; `completions/skill` | same |
| C108 | Jobs registry | `delegate/jobs`, `jobs/local`, `jobs/tools`, `delegate/steer` | JOBS-1, JOBS-2, JOBS-3 | Job record, chunk ring with `Peek`/`Commit`, host-exit settlement, deadlines, steering | jobs-schedule-goal-plan.md |
| C109 | Tool endpoint | `tools/endpoint` | TOOLS-4 | Unix socket (loopback fallback on Windows) per process; one JSON-RPC request per connection; call tokens; outcomes `ok`..`unavailable` | tools.md |
| C110 | `dsh tool` | `cli/toolcmd` | CLI-6 | `call`, `list`, `describe`; JSON-pointer selector; outcome to exit code | app-cli.md |
| C111 | Script-call preset switch | `program` | PTC-1 | `AllowScriptCalls`, `ScriptLimits()` | ptc-workflow.md |
| C112 | Pseudo-terminal | `world/proc` (spec name `proc`) | EXEC-5 | POSIX pty, Windows ConPTY, job object; no cgo | execution.md |
| C113 | Screen | `world/terminal/screen` | EXEC-6 | `Screen` interface, adapter, serializer; golden gate | execution.md |
| C114 | Terminal sessions | `world/terminal`, `terminal/shellpty` | EXEC-7 | Owner-keyed registry, pump per session, readiness tiers, `Attach` with bounded queues | execution.md |
| C115 | Persistent shells | `world/shellexec/tools` | EXEC-10 | Per-owner bash and pwsh session with a queue | execution.md |
| C116 | Seatbelt backend | `world/sandbox/local` (darwin) | SANDBOX-5 | Profile builder; built and cross-compiled; run per Q `m4-macos-scope` | sandbox-ssh.md |
| C117 | Windows restricted token | `world/sandbox/winacl`, `world/sandbox/local`, `cmd/dsh` | SANDBOX-6 | `CreateRestrictedToken`; ACL grants written to a journal table before applied, undone by `dsh sandbox cleanup` | sandbox-ssh.md |
| C118 | Endpoint reach from a sandbox | `world/sandbox/local` | SANDBOX-7 | Bind `tools.Service.EndpointDir()` into every backend (sandbox-ssh.md sec. 6.1) | sandbox-ssh.md |
| C119 | SSH connection | `world/ssh`, `world/ssh/helper`, `cmd/dsh` | SANDBOX-8 | `ssh.Connection` = OpenSSH child + yamux; JSON-RPC streams to a helper installed by `dsh ssh install` | sandbox-ssh.md |
| C120 | Remote world | `world/ssh` | SANDBOX-9 | Remote filesystem, process and terminal providers behind the local seams | sandbox-ssh.md |
| C121 | Lineage and limits | `delegate/subagent` | SUBAGENT-2, SUBAGENT-3 | Ledger fold, depth and fan-out limits, unpublished-child delete (H-10) | subagent-team.md |
| C122 | In-process children | `delegate/subagent/local` | SUBAGENT-4 | Child forked from a prefix, bound `Via` its creator, sandbox cap | subagent-team.md |
| C123 | Agent messaging | `delegate/subagent` | SUBAGENT-5 | Durable messages, source `agent-message` | subagent-team.md |
| C124 | Subagent tools | `delegate/subagent/tools` | SUBAGENT-6 | Spawn, wait, message tools with route validation | subagent-team.md |
| C125 | Team board | `delegate/subagent` (`team.Board`, *proposed* `delegate/team`) | SUBAGENT-9 | `teamBoard` fold with an owner principal as actor | subagent-team.md |
| C126 | Schedules | `delegate/schedule`, `schedule/tools`, `delegate/authority` | JOBS-4, JOBS-5, JOBS-6 | `Resolve(committed, now)`; two schedule tables; receipt transaction (delivered once); `Activator` (H-1) | jobs-schedule-goal-plan.md |
| C127 | Goals | `delegate/goal`, `goal/tools`, `goal/command`, `goal/rounds` | JOBS-7, JOBS-8 | Goal fold and service; rounds driver with fence and budget (H-4) | same |
| C128 | Plan mode | `delegate/plan` | JOBS-9 | Plan fold, guard, exit with a typed review interaction | same |
| C129 | Workflows | `delegate/workflow`, `workflow/engine`, `workflow/tools` | PTC-2..PTC-5 | Start/List/Lookup; `workflow.runs` fold with four v1 event types; `workflow_agent`. M4 runs are **foreground only**: the `workflow` call is the hosting call, its orchestration script receives the call token, and the token is revoked when that call leaves execution (or earlier by `Run.RevokeScriptEnv()` on stop). The job-owned token of DH-ADR-29 / DH-ADR-PTC-7 (`run_in_background`) is PTC-6, P2, not built | ptc-workflow.md |
| C130 | MCP fleet | `connect/mcp/conn`, `connect/mcp`, `mcp/fleet`, `mcp/resources` | CONNECT-1, -2, -3 | `Dial`/`Serve`; servers map with a status cell per entry; tools via `tools.Dynamic`; prompts and resources | mcp-lsp-web-connector.md |
| C131 | On-demand disclosure | `tools` | TOOLS-6 (P2, pulled forward) | Tools disclosed on demand (large MCP sets) | tools.md |
| C132 | Web access | `connect/web`, `web/tools`, `web/guard`, `web/httpfetch` | CONNECT-6, CONNECT-7 | `web_search`, `web_fetch`; egress guard with an address classifier | mcp-lsp-web-connector.md |
| C133 | Plugin manifest and protocol | `wire/plugin/manifest`, `wire/plugin/proto`, `wire/plugin/kit` | EXT-1, EXT-2 | `Manifest`, `Inspect`; protocol v1 structs; host-side session | extensions.md |
| C134 | Plugin host | `wire/plugin`, `wire/plugin/host`, `wire/plugin/entry` | EXT-3..EXT-6 | Capability gate and grant record; `Run`; `plugin.StateChanged`; plugin tools, skills, MCP entries | extensions.md |
| C135 | Plugin manager | `boot/plugins`, `boot/plugins/tool` | BOOT-9 | `List`, `Add` from a local directory (DH-ADR-13); approved copy | boot.md |
| C136 | Keychain | `human/secret/keychain` | HUMAN-8 | Wrap `human/secret` with a keychain key. The sign-in part (`human/authz`, `authz.Service`, `Revoke`) was withdrawn by [DH-ADR-41](../../harness/design.md#dh-adr-41) and is removed by 35.8 | interaction-credentials.md |
| C137 | Installation identity | `human/identity` | HUMAN-9 | Opt-in installation identifier in a `kv` namespace. The sign-in part (`human/account`, vendor sign-in, `Authorizer`) was withdrawn by [DH-ADR-41](../../harness/design.md#dh-adr-41) and is removed by 35.8 | interaction-credentials.md |
| C138 | Vendor provider | `llm/provider/deepseek` | LLM-5 | API-key route with listing and gate, images, and the request header record. The account route was withdrawn by [DH-ADR-41](../../harness/design.md#dh-adr-41) and is removed by 35.8 | llm.md |
| C139 | Vendor services | `connect/web/deepseekapi` | CONNECT-8 | Rate-limited vendor operations | mcp-lsp-web-connector.md |
| C140 | OTLP exporter | `host/telemetry/otlplog` | HOST-5 | `Emit`, `OnBatch`, `Outcome`; no default destination | host-telemetry.md |
| C141 | Feedback | `human/feedback` | HUMAN-10 (held H-15) | Record, withdraw, rate, list; per-item versions | interaction-credentials.md |
| C142 | Office documents | `media/office`, `office/core`, `office/soffice`, `office/raster`, `office/tools` | MEDIA-1..MEDIA-4 | Detect LibreOffice (`office.StatusChanged`), run `soffice` with a bounded tail, rasterise, three tools (H-11) | document-browser-computer.md |
| C143 | ACP agent | `wire/acpwire`, `wire/acpserver` | SDK-9 | ACP over stdio; per-session record; memoised close | sdk-acp-typert.md |
| C144 | Protocol reference and TS client | `wire/protoschema`, `src/sdk` | SDK-10 | Markdown reference from the schema; generated TypeScript client | sdk-acp-typert.md |
| C145 | Python SDK | `src/sdk/python` (*proposed*), Go generator | PYSDK-1..PYSDK-4 | `Harness`, `Session`, transport; generated wire types; wheel writer; `verify_runtime()` | python-sdk.md |
| C146 | Presets | `boot/profile/bundles/{acp,minimal,script}.yml` | BUNDLE-8, BUNDLE-9 | `acp`, `sdk-minimal`, `script` layers | bundle-preset.md |
| C147 | Cleanup observer | `src/go/cordis` | CORDIS-10 | Report each cleanup's start and end | libs/cordis.md |
| C148 | Cleanup watchdog | `boot` (*proposed* `boot/watchdog`) | BOOT-8 | Name a cleanup that does not return | boot.md |
| C149 | Admin commands | `cli/*` | CLI-7 | Admin tree on a home with or without a running host; published surface equals the binary | app-cli.md |
| C150 | Host services for the UI | `host/routes/{jobs,settings,files,terminals}`, `host/userterm`, `host/wsconn`, `host/wsfiles`, `host/access` | API-7..API-10 | Jobs and settings routes; terminals over WebSocket that survive reload; files browse/preview/search/download; principal policies and live revocation | api.md |
| C151 | UI kit and core additions | `ui/core`, `ui/kit` (*proposed* sub-packages per island) | UICORE-8, UIKIT-6..8, UTIL-12 | Pick/drop/paste attachments; two-pane tabs; context menu; shortcut map; one pick-list filter; streaming argument reader | ui-core.md, ui-kit.md |
| C152 | Chat at parity | `ui/chat` (+ Lexical island) | UICHAT-2..5, -7, -8 | Composer island, completion menus, chips, `usertext` view (H-8) | ui-chat.md |
| C153 | Conversation at parity | `ui/transcript`, `ui/toolcards` | UICONV-5, -7, -8 | Cards and transcript parity | ui-conversation.md |
| C154 | Sidebar and side panel | `ui/side*` (*proposed*) + xterm island | UISIDE-2..7, -9 | Files, previews, terminals, session panel (H-20) | ui-sidebar-workspace.md |
| C155 | Settings pages | `ui/settings`, `ui/skillui` (`ui/accountpage` withdrawn by DH-ADR-41) | UISET-1..4, -6..9 | Settings, providers, plugins, permissions, skills, connections (H-16, H-17) | ui-settings-plugins.md |
| C156 | Work views | `ui/work`, `ui/work/board` | UIWORK-1, -4..-10 | Jobs, tree, board, schedules, goals, workflow node (H-18) | ui-work.md |
| C157 | Web product | `ui/*`, `host/web` | WEBAPP-3, -4, -5, -7, -8 | First run, product shell at parity | app-web.md |
| C158 | Catalogues and website | `src/harness/tools/catalog`, website (Hugo) | TOOLCHAIN-7, TOOLCHAIN-8 | Generate catalogues from running registries; build the site | build-test-toolchain.md |
| C159 | Release and operator guide | `tools/goreleaser`, `.github/workflows/release.yml`, docs | TOOLCHAIN-6, TOOLCHAIN-9, ELECTRONBUILDER-1 | Signed archives, checksums, notarisation (46.5), Windows signing (46.6), operator lifecycle | build-test-toolchain.md |
| C160 | Known limits and closure records | `docs/harness/limits/*` (*proposed*), `test/harness/acceptance-index.yaml` | TOOLCHAIN-10 | 177 carried rows as pages; per-stage closure records | build-test-toolchain.md |

### 3.4 Boundary rules (enforced by `archtest` gate rows, TC-39)

1. **One importer per foreign protocol.** `mcp-go` only in `connect/mcp/conn`;
   `acp-go-sdk` only in `wire/acpwire`; `coder/websocket` only in `host/wsconn`;
   `creack/pty` only in `world/proc`; `go-keyring` only in `human/secret/keychain`;
   `yamux` only in `world/ssh`. Hugo never in `dsh`'s dependency graph.
2. **One tool pipeline.** The endpoint (C109), MCP (C130), plugins (C134), workflows
   (C129) and subagents (C124) enter `tools.Service.Call`; none calls a tool body directly.
3. **Call tokens live in memory only.** The token table is in `tools/endpoint`; no store
   table or log event carries one; the only copy outside the table is the one handed to
   the command it was minted for (variable name per tools.md; DH-ADR-29 for `workflow`).
4. **One spawn helper.** `soffice`, `ssh`, plugin processes, MCP stdio servers and
   pty children are started by `world/subprocess` (+ `world/proc` for a pty), with the
   M1 owner and kill ladder.
5. **Sandbox backends behind one seat.** Seatbelt and the restricted token are new
   backends of `world/sandbox/local`; the policy resolver does not branch on OS.
6. **One holder writes a session.** Every non-holder change goes through C91; schedules
   (C126) use the receipt transaction; there is no second driver for a goal (C127).
7. **Remote world is a provider, not a fork.** `world/ssh` implements the existing
   filesystem, process and terminal seams; tools do not import `world/ssh`.
8. **Egress is census-checked.** Every package that can open a connection appears in
   the UTIL-10 census; a new dialer without an entry fails the gate.
9. **UI islands are the only scripts.** Lexical and xterm run as hash-pinned islands; the
   page stays server-rendered (M3 rule kept).
10. **Release tooling is outside the binary.** `tools/catalog`, the website and
    goreleaser configuration are never linked into `dsh`.

---

## 4. Data model

Persistent state lives in the home's SQLite store (session log, folds, tables), the blob
and spill stores, settings layers and, from M4, the OS keychain. Event types are
versioned (`v1`) and registered with the session event registry; a fold is a pure
projection of the log. Field lists name the **key** fields; the area specification owns
the full schema and its migration.

### 4.1 Session, model and storage entities

| Entity | Kind / home | Key fields | Owner | Notes |
|---|---|---|---|---|
| RouteCatalogueEntry | in-memory, from `llm` config | `route_id` (exact), `wire`, `model`, `window_tokens`, `image_budget`, `price`, `auth` (`key` \| `client-session`; `account` withdrawn by DH-ADR-41) | C87, C138 | Exact-id lookup only (H-2); `auth=key` secret read through C136 |
| AdmittedImage | blob + attachment row | `blob_sha256`, `media_type`, `width`, `height`, `downscaled_from`, `session_id` | C88 | Decoded once; reference counted by C95 |
| ForkLineage | session header | `session_id`, `forked_from`, `prefix_seq`, `inherited_count` | C90, C122 | Child sessions fork from a stored prefix |
| LogOnlyRequest | store table | `request_id`, `session_id`, `kind`, `payload`, `requested_by_pid`, `applied_seq` (null until applied) | C91 | Applied exactly once by the lease holder (`DH-E-STORE-5`) |
| SearchDoc / `event_fts` | store tables (FTS5) | `doc_id`, `session_id`, `seq`, `role`, `text_prepared`; FTS5 virtual table over `text_prepared` | C92 | CJK segmentation done in Go before insert; ranked and literal modes |
| ExportArchive | file | `format` (`archive` \| `transcript`), `session_ids`, `blob_refs` | C94 | Quotes recognised on re-import |
| RetentionReference | derived | `kind` (attachment, spill, image, export, terminal log), `blob_sha256`, `holder` | C95 | Blob removed only when every kind reports none |
| ReadStamp | in session fold | `path`, `mtime`, `size`, `hash` | C97 | Edit refused unless a current read stamp exists |
| TaskList | fold (`tools.items`) | `items[] {id, text, state}`, `version` | C100 | Model-owned |
| CompactionGroup | events | `group_id`, `replaces_from_seq`, `replaces_to_seq`, `summary_node`, `purpose=compact` | C103..C105 | Surface view hides shadowed nodes |
| Skill | in-memory catalogue | `name`, `source` (`fs` \| `plugin:<id>` \| `office`), `path`, `description`, `diagnostics[]` | C106, C107 | Plugin skills only under a capability grant |

### 4.2 Jobs, delegation and workflow entities

| Entity | Kind / home | Key fields | Owner | Notes |
|---|---|---|---|---|
| Job | registry + events | `job_id`, `kind` (`shell`, `terminal`, `subagent`) -- at M4 no workflow job (PTC-6, P2) and goal rounds are inbox messages, not jobs, `owner_session`, `state` (`running`, `done`, `failed`, `cancelled`, `lost`), `deadline`, `chunk_ring_cursor` | C108 | `lost` set by host-exit settlement |
| CallToken | **memory only** | `token` (random), `session_id`, `call_id`, `tool_allowlist`, `expires_at`, `limits` | C109 | Never persisted (rule 3) |
| EndpointCall | log event | `call_id`, `tool`, `outcome` (`ok`, `tool-failed`, `refused`, `limit`, `cancelled`, `token-rejected`, `bad-request`, `unavailable`) | C109, C110 | Every call logged (owner decision) |
| LineageRecord | fold (ledger) | `child_session`, `parent_session`, `depth`, `preset`, `published`, `state` | C121 | Unpublished child deletable (STORE-6) |
| AgentMessage | event | `from_session`, `to_session`, `text`, `source=agent-message` | C123 | Durable receipt, wakes during cancellation |
| TeamBoardItem | fold `teamBoard` | `item_id`, `title`, `assignee`, `state`, `actor_principal` | C125 | Owner principal as actor in the UI |
| Schedule | schedule table | `schedule_id`, `revision`, `status`, `rule` (rrule/cron, zone), `target` (`session` \| `new_once` \| `new`), `reserved_session_id`, `next_at`, `retry_at`, `attempt_generation`, **claim** `claim_instance`, `claim_occurrence`, `claim_epoch` | C126 | Compare-and-set claim; dead-claim takeover (DH-ADR-JOBS-7) |
| ScheduleDelivery | delivery history table | `schedule_id`, `occurrence_at`, `message_id` = `sch:<schedule id>:<occurrence>:<attempt generation>`, `state` (`enqueued`, `ran{turn}`, `discarded{cause}`, `skipped`), `missed`, `late_by` | C126 | Inserted only by the epoch-guarded receipt transaction, after the send is durable |
| Goal | fold | `goal_id`, `text`, `budget`, `rounds_used`, `fence`, `stop_reason` | C127 | Stop reason reaches SDK results (H-4) |
| PlanState | `plan/mode` event (log-only, appended at once) + fold | `mode` (`off`, `planning`, `review`), `enforcement` (`enforced` default \| `guidance`), `allow_tools[]`, `inherited_from` (parent session or null), `exit_offered`, `plan_text`, `review_interaction_id` | C128 | Captured once per step; enforcement in sec. 6 F5 (DH-ADR-JOBS-11) |
| WorkflowRun | fold `workflow.runs` (4 event types: run start/end, member start/end) | `run_id`, `workflow`, `hosting_call_id`, `state`, `limits` (`enforced` \| `partial` \| `unavailable`), `members[] {agent, child_session, outcome}` | C129 | Token owned by `hosting_call_id` (the foreground `workflow` call); no job id at M4 -- a job-owned run (`run_in_background`) is PTC-6, P2 |

### 4.3 Execution world entities

| Entity | Kind / home | Key fields | Owner | Notes |
|---|---|---|---|---|
| TerminalSession | in-memory registry (+ log for agent terminals) | `terminal_id`, `owner` (principal or session), `dialect` (`bash`, `pwsh`), `cwd`, `state` (`idle`, `busy`, `exited`), `screen_snapshot` | C113, C114, C150 | Survives a browser reload; cleaned up on owner end |
| PersistentShell | in-memory | `owner_session`, `shell`, `queue_depth`, `terminal_id` | C115 | One send at a time |
| AclGrantJournal | store table | `grant_id`, `path`, `sid`, `rights`, `applied_at`, `undone_at` | C117 | Written **before** the grant; `dsh sandbox cleanup` undoes open rows |
| SeatbeltProfile | generated text | `policy_hash`, `profile` | C116 | Built and unit-tested on every lane; run per Q `m4-macos-scope` |
| SshHelperReceipt | remote home + local kv | `host`, `helper_version`, `helper_sha256`, `installed_at` | C119 | Written by `dsh ssh install` |
| OfficeStatus / OfficeCacheEntry | kv + blob | `soffice_path`, `version`, `status`; `source_sha256`, `target_format`, `pages[]` | C142 | `office.StatusChanged` event |

### 4.4 Connections, plugins, credentials, telemetry

| Entity | Kind / home | Key fields | Owner | Notes |
|---|---|---|---|---|
| McpServerEntry | settings + status cell | `name`, `transport` (`stdio` \| `http`), `command`/`url`, `status` (`starting`, `ready`, `failed`, `stopped`), `tools[]` | C130 | Crash flips the cell; in-flight call ends `tool-failed` |
| PluginApprovedCopy | home directory | `plugin_id`, `source_dir`, `manifest_sha256`, `copy_path`, `approved_at` | C135 | Runs from the copy, never from the source (DH-ADR-13) |
| PluginGrant | grant record | `plugin_id`, `capabilities[]`, `granted_by`, `scope` | C134 | `plugin.StateChanged` on each change |
| KeychainWrappedSecret | secret file + keychain item | `name`, `ciphertext`, `keychain_service`, `keychain_account` | C136 | Plain secret never in a child env or log (`DH-E-HUMAN-3`) |
| AccountState | -- | -- | C137 | Withdrawn by [DH-ADR-41](../../harness/design.md#dh-adr-41): the vendor-account sign-in state; removed by 35.8 |
| FeedbackItem | fold | `item_id`, `session_id`, `rating`, `text`, `version`, `withdrawn` | C141 | Local only at M4 (H-15) |
| OtlpBatchOutcome | in-memory + diag | `seq_from`, `seq_to`, `count`, `status` | C140 | No destination unless configured |
| SettingsLayer | file per layer | `layer` (`default`, `user`, `workspace`, `session`), `version`, `values` | C150, C155 | Edit uses compare-and-set on `version` |

### 4.5 Release entities

| Entity | Kind | Key fields | Owner |
|---|---|---|---|
| ReleaseArtefact | file in the release | `os`, `arch`, `archive`, `sha256`, `signature` (Authenticode / notarisation ticket / detached), `sbom` | C159 |
| Catalogue | generated Markdown/JSON | `kind` (tools, events, settings, commands, routes), `generated_from` (binary version) | C158 |
| KnownLimitPage | Markdown | `ledger_row`, `class` (platform limit \| scope boundary), `decision_link` | C160 |
| ClosureRecord | `acceptance-index.yaml` entry | `stage`, `step`, `scenario`, `os`, `credential` (`none` \| `claude-session` \| `copilot-session`), `result` | C160 |

---

## 5. Interfaces

### 5.1 Go contracts between components (shapes; the area spec owns exact signatures)

| Contract | Provider | Consumers | Shape |
|---|---|---|---|
| Route catalogue | C87 | `wire/sdkserver`, `host/conversation`, C103, C124 | `Lookup(routeID) (Entry, error)` exact id; `List()` |
| Image admission | C88 | sdkserver, C97, C151 | `Admit(ctx, r io.Reader, hint) (Ref, error)` |
| Log-only hand-off | C91 | C141, host routes (never C126: schedules defer to the holder) | `Submit(ctx, sid, change) (requestID, error)`; holder drains in order |
| Tool endpoint | C109 | C110 (client), C118 | one JSON-RPC 2.0 request per connection via `src/sdk/jsonrpc` one-shot; methods `call`, `list`, `describe`; reply `outcome` from the closed list |
| Token minting | C109 | hosting tools only: `world/shellexec` tools and `workflow` (C129), when C111's switch is on | `Mint(sessionID, hostingCallID, limits) Token`; `Revoke(token)` when the hosting call leaves execution; a command started by a nested call gets no token (DH-ADR-TOOLS-6). No job-owned token at M4 |
| Jobs registry | C108 | C114, C115, C124, C150 (C129 only from PTC-6, P2) | `Start`, `Peek(cursor)`, `Commit(cursor)`, `Cancel`, `Deadline(in)` |
| Schedule activation | C126 | `wire/sdkserver` (H-1), C108 | `Activator.Activate(sessionID)`; `Resolve(committed, now)` |
| Terminal attach | C114 | C150, C115 | `Attach(ctx, terminalID) (Stream, ack func(n int))`, bounded queues |
| Sandbox backend | C116, C117 (and M1 bwrap/Landlock) | `world/sandbox/launch` | `Prepare(policy) (Launch, error)`; `EndpointDir()` bound in (C118) |
| World providers | C120 | `world/fs`, `world/subprocess`, C114 | the M1 filesystem/process seams, remote implementation |
| Dynamic tools | C130, C134 | `tools` | `tools.Dynamic` register/unregister set |
| Keychain | C136 | `human/secret`, C87, C137 | `Get/Set/Delete(service, account)` |
| Cleanup observer | C147 | C148 | `OnCleanup(start/end, componentName)` |

### 5.2 HTTP routes added to `dsh web` (all through `host/access` and principal policies, API-10)

| Route | Method | Purpose | Component |
|---|---|---|---|
| `/api/jobs`, `/api/jobs/{id}`, `/api/jobs/{id}/cancel` | GET, POST | Watch and stop jobs | C150 (API-7) |
| `/api/settings/{layer}`, `/api/credentials/{name}` | GET, PUT (version precondition), DELETE | Edit settings and credentials | C150 (API-7) |
| `/api/terminals`, `/api/terminals/{id}/socket` | POST, WebSocket | Terminal create and attach (`host/wsconn`) | C150 (API-8) |
| `/api/files/{wsid}/...` (`list`, `preview`, `search`, `download`) | GET | Files of a session | C150 (API-9) |
| SSE topics `jobs`, `settings`, `access` | SSE | Live jobs, settings changes, revocation reaching open pages | C150 |

Paths are this document's naming; api.md owns the final path table and the M3 rule that
the route table is the single registry holds.

### 5.3 Command line

| Command | Component | Notes |
|---|---|---|
| `dsh tool call <name> [--arg k=v \| --json @file] [--select /ptr]`, `dsh tool list`, `dsh tool describe <name>` | C110 | Exit code per outcome class (app-cli.md sec. 6.2) |
| `dsh ssh install <host>` | C119 | Installs the helper; writes the receipt |
| `dsh sandbox prepare \| status \| cleanup` | C117 | Windows journal; no-op elsewhere |
| `dsh plugin add <dir> \| list \| approve \| remove` | C135 | Local directories only |
| `dsh secret set <name>` | C136 | Prompted value, keychain-wrapped |
| `dsh --acp` (stdio) | C143 | Preset `acp` |
| admin tree (`dsh admin ...`) | C149 | Works with or without a host; surface listed in the catalogue (C158) |
| `/compact`, `/plan`, `/goal` slash commands | C105, C128, C127 | Through the HUMAN-6 command registry, same in UI, SDK, CLI |

### 5.4 Protocols

| Protocol | Peer | Component | Contract source |
|---|---|---|---|
| SDK protocol v1 (stdio JSON-RPC) | Go, TypeScript, Python clients | `wire/sdkserver`, C144, C145 | `src/sdk/protocol` schema; reference generated by C144 |
| ACP | editors | C143 | `acp-go-sdk` types; preset `acp` (C146) |
| Plugin protocol v1 (stdio) | plugin processes | C133, C134 | `wire/plugin/proto` |
| MCP (stdio, streamable HTTP) | MCP servers | C130 | `mcp-go` |
| Tool endpoint (Unix socket; loopback TCP fallback on Windows) | `dsh tool` | C109, C110 | tools.md "Wire: the tool endpoint" |
| SSH helper RPC (JSON-RPC streams over yamux over `ssh`) | `dsh` helper on the remote host | C119 | sandbox-ssh.md |
| OTLP/HTTP JSON logs | operator's collector | C140 | libs/opentelemetry.md |

---

## 6. End-to-end flows

Each flow names the scenario or gate row that proves it (see the contract).

### F1. A script in a shell calls a tool (`dsh tool call`) -- TOOLS-4, CLI-6, SANDBOX-7

```
model --shell tool--> tools pipeline --approve--> world/shellexec (sandboxed, C118 binds EndpointDir)
   C109.Mint(session, call) -> token handed to the child only
   child: dsh tool call read_file --arg path=a.txt
      C110 --unix socket (loopback on Windows)--> C109: verify token, allowlist, limits
      C109 --> tools.Service.Call (same pipeline: decision, approval, scheduler, log EndpointCall)
      C109 <-- result --  reply {outcome: ok, result}
   C110 prints selected JSON; exit 0 (or class code)
   shell call ends --> C109.Revoke(token); later use -> outcome token-rejected
```
Failure: endpoint unreachable inside a backend -> `unavailable`, and the shell result
says so; this is the design.md sec. 9.3 fact proven per backend in TC-12 / 39.x.

### F2. Compaction under window pressure -- CONTEXT-5, CONTEXT-6

1. Before `step/start`, C103 reads the window from C87; usage above threshold.
2. C103 calls `Runtime.Complete` with `Meta.purpose=compact` on the stored prefix.
3. It appends a `CompactionGroup` with `AppendGroup` (C90 rewrite types); the surface
   view shadows the replaced nodes; C104 prunes oversized results and offloads images.
4. The next request is built from the surface; a replayed session reproduces it (golden).
5. The log is append-only: the original nodes stay in the store and are only shadowed on
   the surface; after a close and reopen they read back byte-identical (TC-07, INV-10).
On an `AttemptFailed` with a repairable class (image budget), C104 prunes and retries once.

### F3. A schedule fires with two processes on one home -- JOBS-4..6, DH-E-JOBS-2

Anchored on jobs-schedule-goal-plan.md "Firing a due occurrence" and DH-ADR-JOBS-7.
Every process whose `schedule.service` has `fire: true` runs the same steps; "live" is
area A05's instance record.

```
proc A (holds target session T's lease)          store                 proc B (fire: true)
 1 select rows: status=active, next_at|retry_at <= now          1 same rows
 2 T held by a live process other than me? no                    2 T held by live A -> skip,
                                                                   row shows waiting: target-held
 3 CLAIM (one txn): SET claim_instance=A, claim_occurrence=O,
   claim_epoch=e+1 WHERE revision unchanged AND
   (claim empty OR claim holder not live)          -> A wins (epoch e+1)
 4 resolve target (missing -> pause target-missing; archived -> target-archived;
   new_once/new: reserved id stored in the claim txn; "exists" on retry = success)
 5 SEND one follow-up to T's inbox, message_id = sch:<id>:<O>:<generation>,
   source {kind: schedule}; inbox refuses any id T has ever seen -> duplicate = delivered
   Activator.Activate(T) for SDK sessions (H-1)
 6 RECEIPT (one txn) WHERE claim_epoch = e+1: insert delivery row (enqueued), set next_at
   (or ended), clear claim, prune history.  Stale epoch -> 0 rows -> A abandons silently.
 7 follow: turn claims the message -> ran{turn}; discard -> discarded{cause};
   discard by disposal -> due again under generation+1
```

Crash windows, all closed by the deterministic id plus the epoch fence:

| Crash point | What the next firing host sees | Result |
|---|---|---|
| after 3, before 5 | claim held by a dead instance | takeover (step 3 with holder-not-live), sends once |
| after 5 (send durable), before 6 | claim held by a dead instance, message already in T's log | takeover, step 5 re-sends the **same** id, inbox refuses it as a duplicate, step 6 records the receipt: one message, one delivery row (`DH-T-JOBS-15`) |
| A is slow, not dead, and B took over after A was marked dead | A's step 6 carries epoch e+1, B's claim is e+2 | A's receipt matches 0 rows and is dropped; B's stands (`DH-T-JOBS-14`) |
| send failed (target error) | no receipt | `retry_at` by `retryBackoff`; pause after `maxDeliveryAttempts` |

There is **no hand-off through another process**: a host never claims a row whose target
another live process holds (step 2), so C91's log-only request table is not used for
schedules. A session held by a process without `fire: true` delays its schedules until
the lease is free (carried tradeoff of DH-ADR-JOBS-7).

### F4. Subagent with a host kill -- SUBAGENT-2..6

1. Parent calls the spawn tool (C124); route validated by exact id (C87).
2. C122 forks a child session from the parent prefix, `Via` the creator; C121 records
   lineage (`published=false`) then publishes; a job (C108) tracks it.
3. The child asks a question; it reaches the root's answerer.
4. The host is killed: on restart, host-exit settlement marks the job `lost`; the
   ledger fold shows the child `interrupted`; the parent's wait returns a typed cause.
5. Replay (`llm/replay`) of the parent reads lineage and replays children (H-10).

### F5. Goal rounds and plan mode -- JOBS-7..9

`/goal <text> --budget n` -> C127 records the goal -> each round is an **inbox message**
to the one driver (no second driver) -> fence checked before a round -> budget exhausted
or goal met -> `stop_reason` -> SDK run result (H-4). The driver sends no round while plan
mode is on.

**Plan mode (DH-ADR-JOBS-11, owner decision DH-ADR-34).** Only a person enters it
(`/plan` or the session-creation option); `plan/mode` is appended at once, with or
without an open turn, and captured once per step. With `enforcement: enforced` (default),
three layers apply to every call, whether from the model or from `dsh tool call`:

1. **Deny-only guard** (C128, a pipeline decider): a tool with effects is denied with
   `plan/read-only`; reads pass; a tool in `allow_tools` passes.
2. **Read-only sandbox ceiling for commands**: a shell, terminal or workflow command is
   launched only under a policy capped at read-only (`world/sandbox/policy` takes the
   minimum of the session policy and the ceiling) on bwrap/Landlock, the restricted
   token (C117) and Seatbelt (C116). Where the backend is `partial`, the run is reported
   `partial`.
3. **Denial when the ceiling cannot be applied**: no backend, a remote world without a
   confining helper, or a resolver error -> the command is denied with `plan/read-only`
   and never runs unconfined.

**Children inherit it.** A subagent (C122) or workflow member created while the parent is
in plan mode starts in plan mode (`inherited_from` set), gets the same ceiling, and has no
`exit_plan_mode` tool; its plan returns to the parent. **Leaving** happens only through
the typed review interaction (approve, keep planning, dismiss); with no answerer the
mode stays. `enforcement: guidance` denies nothing and is labelled advice-only.

### F6. Workflow with cancel -- PTC-2..5

```
model --workflow call (hosting call H, foreground)--> C129 Start -> run-start event
  C109.Mint(session, H) -> token + endpoint address in the script's ScriptEnv only
  orchestration script (child of H, under the launch plan's sandbox)
     dsh tool call workflow_agent ... --token--> C109 -> pipeline -> C124 starts member child
       (member child sessions get NO token from the script; a member that runs its own
        shell is a new hosting call with its own token, bounded by the subagent depth limit)
  person cancels in the work view (C156) or the turn is cancelled
     stop ladder: (1) record cause, admit no member (2) Run.RevokeScriptEnv() -> token dead
     (3) script tree killed, nested calls cancelled (4) each member disposed, member-end
     (5) settle within settleTimeout (6) run dir removed, run-end{cancelled}
  H leaves execution -> token deleted by C109 even if (2) was skipped
```
No token outlives H at M4. `run_in_background` and its job-owned token
(DH-ADR-PTC-7, DH-ADR-29) are PTC-6, P2: the argument is not offered because the
pipeline issues no `HostsScripts: job` token in the M4 binary (TC-17 asserts it is
absent from the tool schema).

### F7. MCP server crash mid-call -- CONNECT-1..3

Fleet starts `stdio` server via the spawn helper -> `ready` -> tools registered with
`tools.Dynamic` (on-demand if large, C131) -> call in flight -> server exits -> status
cell `failed`, call ends `tool-failed` with the stderr tail -> tools unregistered ->
restart policy brings it back -> `ready` again; the UI shows each transition.

### F8. Plugin install, approve and run -- EXT-1..6, BOOT-9

`dsh plugin add ./dir` -> C133 `Inspect(manifest)` -> C135 makes the approved copy and
records the manifest hash -> person approves capabilities -> C134 grant record ->
plugin process started from the copy -> handshake on protocol v1 -> tools, skills (C106,
H-12) and MCP entries registered -> `plugin.StateChanged` -> `host/inventory` lists it
(H-9). A changed source directory does not change the running copy until re-approved.

### F9. Windows sandbox prepare and cleanup -- SANDBOX-6, DH-E-SANDBOX-4

`dsh sandbox prepare` -> for each path the policy needs: journal row -> ACL grant ->
`applied_at`. Command run: `CreateRestrictedToken` + job object -> write outside the
policy is denied -> endpoint reachable through the journalled directory grant (or
loopback). `dsh sandbox cleanup` undoes every row with `undone_at IS NULL`, idempotent
after a crash between journal and grant.

### F10. SSH remote world -- SANDBOX-8, -9

`dsh ssh install host` copies the helper and writes the receipt -> a session selects
world `ssh:host` -> C119 starts the operator's `ssh` client as a child (their config,
jump hosts, keys) -> yamux over its stdio -> JSON-RPC streams: fs, process, terminal ->
tools run unchanged against C120's providers -> connection loss -> calls end
`unavailable`, the world reconnects, terminals report `exited`.

### F11. Office document to images -- MEDIA-1..4

C142 detects `soffice` (`office.StatusChanged`) -> tool `office_convert` -> `soffice
--headless --convert-to pdf` via the spawn helper in a temp profile dir, bounded output
tail -> rasterise pages -> images admitted through C88 -> cache entry by source hash.
Missing LibreOffice: the tools are not offered (`When`) and the skill text says why (H-11).

### F12. ACP and Python clients -- SDK-9, PYSDK-1..4

Editor starts `dsh --acp`; C143 maps ACP `session/new`, `session/prompt` and permission
requests onto the SDK session; close is memoised. A Python program `pip install`s the
wheel (C145), `Harness()` resolves and verifies the `dsh` binary (`verify_runtime()`),
starts it on stdio and drives a `Session` with generated wire types.

### F13. Terminal in the browser survives reload -- API-8, EXEC-7, UISIDE

Person opens a terminal (POST) -> C114 registers it with the person as owner -> xterm
island connects the WebSocket -> reload -> new socket `Attach`es, screen snapshot
replayed (C113), then the live stream -> person closes the tab or session ends ->
terminal cleaned up; an agent terminal is handed over on typed input.

### F14. Composer with an attachment -- UICORE-8, UICHAT-2..5

Drop an image on the Lexical island -> upload -> C88 admits -> chip in the composer ->
`@` opens the mention menu (C102 candidates, one pick-list filter UTIL-12) -> send ->
`usertext` view draws chips in the transcript (H-8).

### F15. Settings edited from two processes -- API-7, UISET-1, DH-E-UISET-1

Browser GET layer (version v) -> PUT with `If-Match: v` -> written as v+1 -> SSE
`settings` to every open page -> a `dsh admin` write in another process with stale v is
refused, re-reads, retries.

### F16. Signed release and publication -- TOOLCHAIN-6, ELECTRONBUILDER-1, TOOLCHAIN-8

Tag -> release workflow -> goreleaser builds `CGO_ENABLED=0` archives -> Windows
Authenticode signing (46.6) and macOS notarisation (46.5, per Q `m4-macos-scope` and Q
`m4-signing-hosting`) -> checksums and signatures -> catalogues regenerated from the
binary (C158) and compared to the committed ones -> website built and published ->
operator guide steps install, upgrade, back up and remove the candidate (`DH-E-ELECTRONBUILDER-2`, 46.7).

### F17. M4 closure

Each build stage closes when its TC rows are green on both lanes and its guarded batch
is recorded; S32, S39 and S48 close when every scenario in their lists has a
`ClosureRecord` with `result=pass` on each required OS; DH-S-48 needs S39, S46 and S47.
`built-through` in `acceptance-index.yaml` rises stage by stage; it never skips a stage.

---

## 7. Invariants

| Id | Invariant | Enforced by |
|---|---|---|
| INV-1 | Every tool call, whatever its entry (model, endpoint, MCP, plugin, workflow), passes the one pipeline and is logged | archtest rule 2; TC-10 |
| INV-2 | A call token is never persisted and dies with its call | TC-10 (in-process) |
| INV-3 | A session has one writer; non-holder changes are applied once | TC-02, `DH-E-STORE-5` |
| INV-4 | A schedule occurrence produces at most one message in the target's log (deterministic id + inbox dedup) and exactly one delivery row (epoch-fenced receipt); a dead claim is taken over | TC-16 (`DH-T-JOBS-14`, `-15`), `DH-E-JOBS-2` |
| INV-5 | A Windows ACL grant is journalled before it is applied and is undoable | TC-12, `DH-E-SANDBOX-4` |
| INV-6 | A plain secret never reaches a child environment or a log | TC-21, `DH-E-HUMAN-3` |
| INV-7 | A plugin runs only from its approved copy with granted capabilities | TC-20, `DH-E-BOOT-3` |
| INV-8 | Every package that can dial is in the egress census | TC-04 |
| INV-9 | A blob is removed only when no reference kind holds it | TC-03 |
| INV-10 | Compaction never loses a node from the log; it only shadows it on the surface; the stored events survive a close and reopen byte-identical | TC-07 (`service:sqlite-embedded` half) |
| INV-16 | In plan mode (enforced) no effectful tool runs and no command runs outside the read-only ceiling; a child inherits the mode | TC-16 (`DH-T-JOBS-26..28`) |
| INV-11 | At M4 a call token lives exactly as long as its foreground hosting call (shell tool or `workflow`); no token is handed to a job, and `run_in_background` is not offered (PTC-6, P2) | TC-10, TC-17 |
| INV-12 | The published command surface and catalogues equal the binary | TC-26, TC-36 |
| INV-13 | `dsh` builds with `CGO_ENABLED=0` on every release target | TC-39 |
| INV-14 | A held-open feature (H-15..H-18, H-20) has no reachable control for its waiting part | TC-32, TC-33 |
| INV-15 | A macOS result is never recorded as pass or skip while `macos-return-stage` stands | gate harness check, TC-58 |

---

## Test & Environment Contract

This contract binds [implementation-plan.md](implementation-plan.md) and
[e2e-scenarios.md](e2e-scenarios.md). **The gate host has no docker and no
pre-provisioned services.** Every row names one proof strategy and the dependency the
gate must provide.

### TEC-1 Strategies

| Strategy | Meaning | Where it runs |
|---|---|---|
| `in-process` | Pure Go unit/logic test; zero external I/O (fakes for clock, store seam, network) | `go test ./...` on both gate lanes (`tools/harness-gate/lanes/win.ps1`, `wsl.sh`) |
| `golden` | Committed snapshot under `testdata/` compared byte for byte (`internal/testkit/golden`); used for equality and "unchanged after" proofs | both lanes |
| `service:<name>` | Needs a live backing service. **Never inline**: it is either *ephemeral* (started and torn down by the test itself from bundled code) or *provided* (operator supplies it; a preflight proves it before the row runs and the row fails, not skips, when the preflight fails) | lane or real-environment run (impl.md sec. 7.2) |
| `lab` | Physical or OS-specific machine not available to the gate | recorded per impl.md sec. 7.2 run procedure |

Venue column: `gate` (closes a build step; the gate host has no browser, no docker, no
services), `browser-lane` (the M3 hosted-runner workflow
`.github/workflows/harness-browser-lane.yml`, a **required check** for closing the UI
stages, never a gate row -- M3-C-15), `guarded` (named batch, scratch home, the operator
triggers it), `acceptance` (S32, S39, S48 lists).

**How a browser is provided.** The gate never needs one: `internal/testkit/browser`
says "Chromium is a provided service, never a gate dependency; the gate runs only the
preflight's tests, against the stub browser in testdata/stubbrowser". Provisioning is
the browser-lane workflow's job: on the hosted `ubuntu-latest` and `windows-latest`
images it resolves the image's preinstalled Chrome, prints its version, exports it as
`DSH_BROWSER`, builds `dsh`, and runs `go test -tags scenario -run '^TestLane'`;
`browser.Require` fails (never skips) when the binary is missing, older than
`MinMajor`, or hangs. M4 extends that workflow with one job step per UI stage
(`TestLane` suites under `internal/testkit/web/...` for S40..S45) rather than adding
browsers to the gate. Firefox has no automated driver (DH-ADR-39): its rows are the
manual checklist of the S48 run, executed on an operator machine. Safari is macOS.

### TEC-2 Ephemeral services (bundled; no install, no docker)

| Service | How the test provides it | Honest because |
|---|---|---|
| `service:sqlite-embedded` | `modernc.org/sqlite` v1.62.0 in-process, temp home (`testkit/temphome`) | FTS5 is compiled into modernc's build; search needs **no** loadable extension. TC-03 asserts `CREATE VIRTUAL TABLE ... USING fts5` succeeds on both lanes |
| `service:tempfs` | `t.TempDir()` homes and workspaces | none needed |
| `service:loopback-http` | `httptest` servers: fake providers for every wire (C87, C138), fake web search/fetch targets, `testkit/faultserver` | loopback only; census allows it |
| `service:dsh-process` | `testkit/dshbin` builds `dsh` once; `testkit/launcher` starts several processes on one home | real binary, real store |
| `service:stub-mcp` | Stub MCP server built from `mcp-go` in `testkit` (stdio and HTTP) | same module as production |
| `service:stub-plugin` | Stub plugin binary built from `wire/plugin/kit` | protocol v1 both sides |
| `service:fake-ssh` | A test `ssh` executable that pipes stdio to an in-process helper (`testkit`); proves yamux framing and the helper RPC | an sshd is an OS service, so the real `ssh` path is the provided `service:ssh-scratch-account`, never claimed here |
| `service:otlp-sink` | `httptest` OTLP/HTTP JSON receiver | exporter is stdlib HTTP |
| `service:fake-soffice` | Test binary that answers `--version` and writes a fixed PDF | proves the process handling; real conversion is `service:libreoffice` |
| `service:go-toolchain` | the lane's Go (`go-floor-1-27-4`) for cross-builds and archtest | already on the lanes |
| `service:git` | `git` binary on both lanes (M1 lanes require it) | used by C98 tests on a temp repo |

### TEC-3 Provided services (preflight first; fail on preflight failure)

| Service | Provided how | Preflight | Used by |
|---|---|---|---|
| `service:windows-host` | Gate lane `win.ps1` (native Windows) | `ver`, ConPTY available, not elevated | C112, C117, Windows scenarios |
| `service:linux-wsl` | Gate lane `wsl.sh` | `bwrap --version`, Landlock ABI | Linux scenarios |
| `service:model-route-claude-code` / `service:model-route-copilot` | Operator's signed-in session (`models-signed-in-claude-copilot`); credential field `claude-session` / `copilot-session` | one tiny completion | S32, S39 real-model scenarios |
| `service:ssh-scratch-account` | Operator-provided host + scratch account reachable with their OpenSSH config (E3) | `ssh -o BatchMode=yes host true` | 28.3, S39 |
| `service:libreoffice` | Operator-installed LibreOffice (DH-ADR-20, E4) | `soffice --version` | S39 office scenarios |
| `service:mcp-servers` | Operator-installed third-party MCP servers listed in E4 | each starts and lists tools | S39 |
| `service:os-keychain` | The lane user's real keychain (Windows Credential Manager; Secret Service on Linux requires a session bus in WSL) | write/read/delete a probe item | 35.7 `DH-E-HUMAN-3` |
| `service:vendor-key` | Vendor API key supplied at run time to the secret store (E6), never committed (was `service:vendor-account`; its sign-in probe was withdrawn by [DH-ADR-41](../../harness/design.md#dh-adr-41)) -- **conflicts with `models-signed-in-claude-copilot`**, Q `m4-provider-credentials` | one listing request on route `deepseek-official` | 35.7 `DH-E-LLM-6`, LLM-4/-5 real runs |
| `service:acp-client` | An ACP-speaking editor or the reference client (E7) | `initialize` round trip | S39 ACP scenarios |
| `service:python-runtime` | CPython 3 with `pip` on the lane (E7) | `python -m pip --version` | PYSDK scenarios |
| `service:clean-vm` | Fresh Windows / Linux VM without Go (E7) | no `go` on PATH | 46.7, install scenarios |
| `service:chromium` | The hosted runner image's preinstalled Chrome, exported as `DSH_BROWSER` by `harness-browser-lane.yml` (ubuntu-latest, windows-latest); on an operator machine for S48, a pinned Chrome for Testing path in `DSH_BROWSER` | `browser.Require`: binary resolves, major >= `MinMajor`, starts headless within its deadline; fails, never skips | `browser-lane` halves of TC-28..TC-35; S48 |
| `service:firefox` | Operator-installed Firefox on the S48 run machine; manual checklist (no second driver, DH-ADR-39) | `firefox --version` recorded in the closure record | S48 manual rows |
| `service:signing-identity` | Authenticode certificate (and Apple Developer ID if macOS is in) -- **open, design.md sec. 9.3**, Q `m4-signing-hosting` | sign a probe file | 46.5, 46.6 |
| `service:website-host` | Hosting for the documentation site -- **open**, Q `m4-signing-hosting` | publish a probe page | 46.2 / TOOLCHAIN-8 publication |
| macOS host | none: **out of scope (`macos-return-stage`)** unless Q `m4-macos-scope` changes it | -- | SANDBOX-5 run, darwin pty run, 46.5, Safari |

### TEC-4 Contract rows

| TC | Acceptance area (deliverables) | Strategy | Dependency and how the gate provides it | Venue |
|---|---|---|---|---|
| TC-01 | Providers, catalogue, image admission, default model (LLM-4, STORAGE-4, AGENT-8/9; H-2, H-3, H-5) | in-process + `service:loopback-http` | fake provider per wire via `httptest` | gate |
| TC-02 | Fork, rewrite, log-only hand-off (SESSION-6/7/9, STORE-11) | `service:sqlite-embedded` + `service:dsh-process` | two `dsh` processes on a temp home | gate |
| TC-03 | Search, listing, export, retention (VIEW-6/7/8, STORAGE-9) | `service:sqlite-embedded` + `golden` (export bytes) | modernc FTS5; committed export snapshot | gate |
| TC-04 | Proxy, egress census, time (UTIL-9/10/11) | in-process + `golden` (census list) | census compared to `go list -deps` | gate |
| TC-05 | File features (FS-5/7/10) | in-process + `service:tempfs` | temp workspace | gate |
| TC-06 | Changed files, loop reminders, task list (FS-9, TOOLS-7/8) | `service:git` + in-process | lane `git` on a temp repo | gate |
| TC-07 | Compaction, pruning, `/compact` (CONTEXT-5/6/7) | in-process (threshold, group shape) + `golden` (request rebuilt after compaction equals the committed request) + **`service:sqlite-embedded`** (persisted preservation: record a session on a temp home, dump every stored event row, compact, close the store, reopen it, assert every pre-compaction row is still present byte-identical and only the new `CompactionGroup` rows were added; the surface view hides the shadowed nodes and the full log view does not) | recorded model via `testkit/model`; modernc in-process on a `t.TempDir()` home | gate |
| TC-08 | Clock, mentions, skills (CONTEXT-3/4/8/9; H-6) | in-process + `service:tempfs` | skill files in a temp dir | gate |
| TC-09 | Jobs registry (JOBS-1/2/3) | in-process + `service:dsh-process` (host-exit settlement) | kill the process in test | gate |
| TC-10 | Endpoint, tokens, `dsh tool`, preset switch (TOOLS-4, CLI-6, PTC-1) | `service:dsh-process` | real binary calls its own endpoint | gate |
| TC-11 | pty, screen, terminals, persistent shells (EXEC-5/6/7/10) | `service:windows-host` / `service:linux-wsl` + `golden` (screen serializer) | both lanes; darwin build only | gate; 27.8 guarded |
| TC-12 | Windows restricted token, journal, endpoint reach (SANDBOX-6/7) | `service:windows-host` | native lane, non-elevated | gate; 27.9 guarded |
| TC-13 | Seatbelt profile (SANDBOX-5) | in-process + `golden` (generated profile) | text only; run = macOS host, out of scope | gate (build); acceptance per Q `m4-macos-scope` |
| TC-14 | SSH and remote world (SANDBOX-8/9) | in-process + `service:fake-ssh` on gate; `service:ssh-scratch-account` guarded | see TEC-2/TEC-3 | gate; 28.3 guarded |
| TC-15 | Subagents, team board (SUBAGENT-2..6, -9; H-10; DH-T-SUBAGENT-3/4/14) | in-process + `service:dsh-process` + `golden` (replay with children) | recorded model | gate |
| TC-16 | Schedules, goals, plan mode (JOBS-4..9; H-1, H-4) | **Schedules:** `service:sqlite-embedded` + `service:dsh-process` -- two service instances on one temp-home database file race one occurrence (one claim wins; dead-claim takeover; stale-epoch receipt refused, `DH-T-JOBS-14`); fault injected after send and before receipt, then a second instance: one message in the target's log, one delivery row (`DH-T-JOBS-15`); target held by another live instance is deferred (`-16`). **Plan mode:** in-process with a fake sandbox resolver -- effectful tool denied `plan/read-only` through the executor and through `dsh tool call`; command runs only under the read-only ceiling; denied when the fake resolver cannot apply it; `guidance` denies nothing; child inherits and has no exit tool (`DH-T-JOBS-26..28`); plus `service:linux-wsl` / `service:windows-host` lane run proving a write under the ceiling fails on bwrap and on the restricted token. Goals: in-process, fake clock | temp home; both gate lanes | gate; 30.8 guarded |
| TC-17 | Workflows (PTC-2..5) | in-process + `service:dsh-process`: the script's token is rejected (`token-rejected`) after `RevokeScriptEnv` and after the hosting call ends; `run_in_background` is absent from the tool schema; stop ladder order | recorded model | gate |
| TC-18 | MCP fleet, disclosure (CONNECT-1/2/3, TOOLS-6) | `service:stub-mcp` | built in `testkit` | gate |
| TC-19 | Web access and guard (CONNECT-6/7) | `service:loopback-http` + in-process (address classifier) | `httptest` | gate |
| TC-20 | Plugins (EXT-1..6, BOOT-9; H-9, H-12) | `service:stub-plugin` + `service:tempfs` | built in `testkit` | gate; 34.9 guarded |
| TC-21 | Keychain, installation identity, vendor driver and services (HUMAN-8/9, LLM-5, CONNECT-8) | in-process (fake keychain, fake vendor via `service:loopback-http`); real: `service:os-keychain`, `service:vendor-key` | real ones only in 35.7 | gate; 35.7 guarded |
| TC-22 | OTLP export, feedback (HOST-5, HUMAN-10) | `service:otlp-sink` + `service:sqlite-embedded` | `httptest` | gate |
| TC-23 | Office (MEDIA-1..4; H-11) | `service:fake-soffice` on gate; `service:libreoffice` in S39 | see TEC-2/TEC-3 | gate; acceptance |
| TC-24 | ACP, protocol reference, TS client (SDK-9/10) | in-process (ACP pipes) + `golden` (reference Markdown, generated TS) | none | gate |
| TC-25 | Python SDK, presets (PYSDK-1..4, BUNDLE-8/9) | `golden` (generated Python) + `service:python-runtime` (wheel install test) | lane CPython; preflight fails the row if absent | gate (golden); acceptance (install) |
| TC-26 | Cleanup observer, watchdog, admin commands (CORDIS-10, BOOT-8, CLI-7) | in-process + `golden` (command surface) | none | gate; 38.4 guarded |
| TC-27 | UI services (API-7..10) | `service:dsh-process` + `service:loopback-http` client | real `dsh web` on loopback | gate |
| TC-28 | Kit and core additions (UICORE-8, UIKIT-6..8, UTIL-12) | gate: in-process (pick-list filter, shortcut map, streaming argument reader) + `golden` (rendered HTML, island hash list); browser-lane: `service:chromium` (drop/paste upload, two-pane tabs, context menu) | gate: none; browser-lane: `DSH_BROWSER` from the hosted image | gate + browser-lane |
| TC-29 | Chat at parity (UICHAT-2..8; H-8) | gate: `golden` (server-rendered composer, `usertext` view) + in-process (completion candidates); browser-lane: `service:chromium` (Lexical island typing, chips, menus) | as TC-28 | gate + browser-lane |
| TC-30 | Conversation at parity (UICONV-5/7/8) | gate: `golden` (transcript and card HTML); browser-lane: `service:chromium` (live stream rendering) | as TC-28 | gate + browser-lane |
| TC-31 | Sidebar, panel, files, terminals (UISIDE-2..7, -9) | gate: `service:dsh-process` + `service:loopback-http` (files and terminal routes, WebSocket attach/reattach from a Go client) + `golden` (panel HTML); browser-lane: `service:chromium` (xterm island survives reload) | as TC-28 | gate + browser-lane; 42.8 guarded |
| TC-32 | Settings pages (UISET-*; H-16/17 absent; H-22) | gate: `golden` (pages; no control for the H-16/H-17 waiting parts) + `service:dsh-process` (version-preconditioned PUT); browser-lane: `service:chromium` (edit and live update) | as TC-28 | gate + browser-lane; 43.9 guarded |
| TC-33 | Work views (UIWORK-*; H-18 absent) | gate: `golden` (views; no background-run job id) + in-process (folds to view model); browser-lane: `service:chromium` (cancel a job and a workflow) | as TC-28 | gate + browser-lane |
| TC-34 | Web product first run (WEBAPP-3/4/5) | gate: `service:dsh-process` on a temp home + `service:loopback-http` client (first-run redirects and state); browser-lane: `service:chromium` (first-run flow in a page) | as TC-28 | gate + browser-lane |
| TC-35 | Web product at parity (WEBAPP-7/8) | gate: `golden` (shell HTML, CSP header); browser-lane: `service:chromium` (CSP-violation-free load, recorder evidence) | as TC-28 | gate + browser-lane |
| TC-36 | Catalogues and website build (TOOLCHAIN-7/8) | `golden` (catalogues equal the binary) + `service:go-toolchain` | Hugo run in tools module | gate; publication = `service:website-host` |
| TC-37 | Release, signing, operator guide (TOOLCHAIN-6/9, ELECTRONBUILDER-1) | `service:go-toolchain` (unsigned rehearsal) on gate; `service:signing-identity`, `service:clean-vm` for 46.5/46.6/46.7 | provided | gate (rehearsal); 46.7 guarded |
| TC-38 | Known-limits pages (TOOLCHAIN-10, 177 rows) | `golden` + `tools/harness-trace` link check | none | gate |
| TC-39 | Boundary rules, `CGO_ENABLED=0` cross-build (INV-13, sec. 3.4) | in-process (archtest) + `service:go-toolchain` | lane Go | gate |
| TC-40..TC-43 | DH-S-32: 17 Linux scenarios (LLM-2, -4, VIEW-3, CONTEXT-1/3/4/5, UTIL-4, PTC-5, UICONV-5, JOBS-3, -4, SUBAGENT-1, -2, -6, -3, PTC-1) | `service:linux-wsl` + `service:model-route-claude-code` or `-copilot`; LLM-4 per Q `m4-provider-credentials` | provided | acceptance |
| TC-44..TC-52 | DH-S-39: 44 scenarios, E1..E7 (39.1..39.20) | `service:windows-host`, `service:linux-wsl`, plus per scenario `ssh-scratch-account`, `libreoffice`, `mcp-servers`, `os-keychain`, `acp-client`, `python-runtime`, `clean-vm`; macOS rows out of scope | provided, preflighted | acceptance |
| TC-53..TC-58 | DH-S-48: 40 browser and release scenarios (48.1..48.15) | `service:chromium`, `service:firefox`, signed candidate (`service:signing-identity`), `service:clean-vm`; Safari = macOS, out of scope | provided | acceptance |

### TEC-5 Rules for downstream documents

1. implementation-plan.md must attach each step to its TC row and must not mark a
   `service:` row as satisfied by an inline or mocked check; mocks belong to the
   `in-process` half of the row only.
2. e2e-scenarios.md must list, per scenario, the provided services and the credential
   value (`none`, `claude-session`, `copilot-session`); no scenario uses an API key unless
   Q `m4-provider-credentials` permits it.
3. A failed preflight records `fail (preflight: <service>)`, never `skip`.
4. A macOS row is recorded `out of scope (macos-return-stage)` -- never pass, never skip
   (INV-15) -- unless Q `m4-macos-scope` is answered otherwise.
5. `golden` files are regenerated only by an explicit `-update` run reviewed in the
   same commit; a golden that changes without a reason line fails review.
6. Real-model runs use the signed-in routes; replay (`llm/replay`) is the gate's stand-in
   and never counts as an acceptance pass.
7. A `browser-lane` half is never satisfied on the gate and never by the stub browser;
   a UI step closes only when its gate half and its browser-lane half are both green.

---

## 8. Risks, open items and inconsistencies

### 8.1 Risks

| Id | Risk | Effect | Mitigation / owner |
|---|---|---|---|
| R-01 | M3 not reached (22.12 open) and `built-through: DH-S-11` | Strictly, M4 has no entry | Q `m4-entry`; recommended: build M4 stages, but DH-S-48 cannot close before 22.12 does |
| R-02 | `macos-return-stage` vs SANDBOX-5, darwin pty, 46.5 notarisation, Safari, three-OS 27.8 | M4 "reached" undefinable as written | Q `m4-macos-scope`; rows recorded "out of scope" (INV-15) |
| R-03 | `models-signed-in-claude-copilot` vs key providers (LLM-4), the vendor key route (LLM-5/6, CONNECT-8), E1 "API key" | Real-run proof impossible without a key | Q `m4-provider-credentials`; gate proof stays `service:loopback-http` |
| R-04 | Signing certificates and website hosting open (design.md sec. 9.3) | 46.5, 46.6 and publication cannot tick; no signed release | Q `m4-signing-hosting` |
| R-05 | Endpoint reachability from each sandbox backend unproven (Windows Unix socket open) | `dsh tool` fails inside the sandbox | Loopback fallback designed in C109; TC-12 proves on the native lane |
| R-06 | pty and keychain modules without cgo unproven (F-3) | Release build breaks | TC-39 cross-build is the first gate row of S27 and S35 |
| R-07 | Secret Service under WSL needs a session bus | `DH-E-HUMAN-3` cannot run on the Linux lane | Preflight fails the row loudly; operator provides a bus or records the lane limit (TOOLCHAIN-10) |
| R-08 | yamux licence (MPL-2.0) is an unconfirmed default | Licence review may force `smux` | Seam is one importer (`world/ssh`); swap is local |
| R-09 | Size: 170 deliverables at 13 story points | Schedule overrun | implementation-plan.md orders by impl.md sec. 3.1; acceptance stages are the gates that matter |
| R-10 | modernc FTS5 tokenizer behaviour for CJK | Search misses | Segmentation is done in Go before insert (session-views.md); golden corpus in TC-03 |

### 8.2 Still disabled or open at M4 end

H-15, H-16, H-17, H-18, H-20 (sec. 1.2); scenarios placed later (sec. 1.3); unresolved
debt items owned here: `bash-sandbox.2`, `sandbox.3` (S27) and
`llm-deepseek-account.4`, `protocol.ts:245` (S35) -- each closes or becomes a
known-limit page in C160.

### 8.3 Inconsistencies noticed

| Id | Where | What | Proposed resolution |
|---|---|---|---|
| I-1 | Sibling docs | tech-spec.md, implementation-plan.md and e2e-scenarios.md did not exist when this was written | Next iteration aligns TC ids and component ids with them |
| I-2 | impl.md S27, S35, S39, S46 vs owner decision `macos-return-stage` | impl.md requires macOS runs | Q `m4-macos-scope` |
| I-3 | impl.md sec. 7.1 E1 "API key" vs `models-signed-in-claude-copilot` | conflicting credential | Q `m4-provider-credentials` |
| I-4 | M5 tech-spec M5-Q-10 | SUBAGENT-6 missing from the M4 disabled list | This document keeps SUBAGENT-6 enabled (it is built and proven in S29/S32); M5 to align |
| I-5 | api.md vs sec. 5.2 | Route paths here are illustrative | api.md governs; e2e-scenarios.md cites api.md paths |
| I-6 | execution.md names the pty package `proc` | No `internal/world` prefix stated | This document uses `internal/world/proc`; area author to confirm |
