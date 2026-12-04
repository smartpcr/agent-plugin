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
