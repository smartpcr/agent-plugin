# Known limits: Model providers

Step 47.2 of [DH-S-47](../impl.md#dh-s-47). Area specification: [areas/llm.md](../areas/llm.md). 3 rows: 1 platform limit and 2 scope boundaries, every unit of the merged [ledger](../trace/ledger.jsonl) with `stage: DH-S-47` for this area, as the [register](../debt/carried-core.md) (sections 6 and 7) words them. A platform limit is a fact of a platform or third party that no design removes; a scope boundary is a line a decision draws on purpose.

**Platform** says where the limit applies: `any` (every platform; Go-runtime limits and every scope boundary), `linux`, `windows`, `macos`, `linux+windows`, or `macos+windows`. A `macos` row is page text only at M4: macOS is not run until its return stage (D-2). **Unit** is the ledger id without its `UP-DEBT-limit.packages.` prefix. **Decision** is the record that states the limit. **The product shows** names the surface that states it where the product has one; the evidence of each row is in the Exit table of [DH-S-47](../../stories/harness-DSH-M4/evidence/DH-S-47.md#exit-table).

| Unit | Class | Platform | The limit | Decision | The product shows |
|---|---|---|---|---|---|
| `llm.llm-deepseek-account.3` | platform-limit | `any` | The vendor's version gate is evaluated in the client, so a modified client can request any model id. | register sec. 6, "Client and server" | page text only |
| `llm.llm-deepseek.5` | scope-boundary | `any` | Images are input only and are sent as bytes the harness holds; a provider is never given a URL, and assistant image output is not supported. | [DH-ADR-LLM-3](../areas/llm.md#dh-adr-llm-3), [DH-D-LLM-5](../areas/llm.md#dh-d-llm-5) | page text only |
| `llm.token-meter.1` | scope-boundary | `any` | Token counts for text are a calibrated estimate, not an exact count. | [DH-ADR-LLM-9](../areas/llm.md#dh-adr-llm-9) | the meter's text count is a character heuristic scaled by the provider's last reported ratio, `meter.EstimateText` and `meter.Calibration` (`TestUsageFoldedFromSettlements`) |
