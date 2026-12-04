## Iteration 16 — Office rows per operator pin 2 (0c0e4709)

- MEDIA-3: no persistent soffice needed (pin supersedes earlier note). Runner run timeout now 90s
  (cold one-line conversion 44–50s on this host), hanging job 100000 rows so it outlasts 90s.
- MEDIA-2 render route: scripted endpoint answers GET /models with an image-capable listing
  (id = DSH_SCENARIO_MEDIA_MODEL); MEDIA layer sets llm.deepseek `listing: follow` and inserts
  llm.catalogue with a deepseek-official entry carrying an image budget.
- Office gate on 0c0e4709: files/gate-iter16.log (pid in .forge/waiting.json).
- NEXT: read "office: LibreOffice failed" tail for MEDIA-2 pptx exit 1 (pin: likely sandbox) before
  touching the deck; plumb sandbox enforcement (Partial/network) into office tool results
  (soffice run Confinement -> Result -> tools report) — not started.
- EXT-1/2/4 regression after the 82750afb readiness wait (2m closing-request timeouts) still open:
  instrument start marks; if a mark never ends, end marks from bridge.publish per plugin or revert
  the host wiring.

## Gate result on 0c0e4709 (files/gate-iter16.log, 418s, FAIL; MEDIA-1 pass)
- MEDIA-2: image refusal GONE (route fix works). Now fails: "office_render: no attachment store is
  mounted to keep page images" -> NEXT: mount storage.attachments (builtin AttachmentsName,
  boot/builtin/storage.go:30) in cpoMediaLayer; first check the sdk profile does not already mount
  it (duplicate id/provider). pptx exit-1 not reached yet in this run.
- MEDIA-3: 100000 rows crashed soffice with exit 3221226505 (0xC0000409, fail-fast), not a hang.
  NEXT: go back to 50000 rows (it hung before) and measure that it outlasts 90s, or make the hang
  come from something else that cannot crash (e.g. a longer dependent chain split across sheets).
