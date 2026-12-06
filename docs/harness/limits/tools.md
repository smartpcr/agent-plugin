# Known limits: Tools

Step 47.1 of [DH-S-47](../impl.md#dh-s-47). Area specification: [areas/tools.md](../areas/tools.md). 6 rows: 1 platform limit and 5 scope boundaries, every unit of the merged [ledger](../trace/ledger.jsonl) with `stage: DH-S-47` for this area, as the [register](../debt/carried-core.md) (sections 6 and 7) words them. A platform limit is a fact of a platform or third party that no design removes; a scope boundary is a line a decision draws on purpose.

**Platform** says where the limit applies: `any` (every platform; Go-runtime limits and every scope boundary), `linux`, `windows`, `macos`, `linux+windows`, or `macos+windows`. A `macos` row is page text only at M4: macOS is not run until its return stage (D-2). **Unit** is the ledger id without its `UP-DEBT-limit.packages.` prefix. **Decision** is the record that states the limit. **The product shows** names the surface that states it where the product has one; the evidence of each row is in the Exit table of [DH-S-47](../../stories/harness-DSH-M4/evidence/DH-S-47.md#exit-table).

| Unit | Class | Platform | The limit | Decision | The product shows |
|---|---|---|---|---|---|
| `core.tool-executor-native.1` | platform-limit | `any` | A tool body that runs inside the host and ignores cancellation cannot be stopped by the host. | [DH-ADR-TOOLS-5](../areas/tools.md#dh-adr-tools-5), [DH-D-TOOLS-3](../areas/tools.md#dh-d-tools-3), [DH-ADR-4](../design.md#dh-adr-4) | tool result of a detached body: "outcome unknown" |
| `core.tools.2` | scope-boundary | `any` | A policy listener cannot rewrite the arguments of a tool call. | [DH-ADR-TOOLS-3](../areas/tools.md#dh-adr-tools-3), [DH-D-TOOLS-2](../areas/tools.md#dh-d-tools-2) | page text only |
| `guard.repeat-tool-reminder.4` | scope-boundary | `any` | The repeat reminder counts a parent and its subagent separately. | [DH-ADR-TOOLS-9](../areas/tools.md#dh-adr-tools-9), [DH-D-TOOLS-7](../areas/tools.md#dh-d-tools-7) | page text only |
| `todo.tool-todo.1` | scope-boundary | `any` | A todo list belongs to one agent session; there is no shared, subagent or team list. | [DH-ADR-TOOLS-10](../areas/tools.md#dh-adr-tools-10), [DH-D-TOOLS-8](../areas/tools.md#dh-d-tools-8) | page text only |
| `todo.tool-todo.2` | scope-boundary | `any` | A todo item is content plus one of three states, with no id, priority or active-form field. | [DH-ADR-TOOLS-10](../areas/tools.md#dh-adr-tools-10), [DH-D-TOOLS-8](../areas/tools.md#dh-d-tools-8) | page text only |
| `todo.tool-todo.3` | scope-boundary | `any` | Replacing the whole list is the only todo operation. | [DH-ADR-TOOLS-10](../areas/tools.md#dh-adr-tools-10), [DH-D-TOOLS-8](../areas/tools.md#dh-d-tools-8) | page text only |
