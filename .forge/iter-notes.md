
## Iteration 14 — EXT diagnosis (gate-iter13 on 34999f0d)

- EXT-4 now starts its process (fleet lookup fix). EXT-1 now starts too: plugin_manager lists
  ext1 `running` with plugin__ext1__probe/slow/greet, yet the same session's calls answer
  `tools/not-started: ... is not a registered tool` and EXT-4's request offers no mcp__ext4mcp__echo.
- `tools/core` registry is single (only tools/core provides tools.Key); `registered()` scans
  every layer, so at call time the plugin's set is NOT registered. The listing's Tools come from the
  bridge descriptor after a successful RegisterSet, so registration happens — just later.
- Hypothesis (to verify first): the runner waits only for the plugin's *process* (`extProcs`),
  then sends the turn at once; the tools register after the protocol handshake/listing, which is
  slower under the Windows sandbox. The turn's step view is fixed before that.
- Planned product change (operator: change the product to match the runner): a bounded wait for
  starting plugins before a step fixes its tool view — plugin.host tracks entries between start and
  first published generation (bridge.publish / mcpEntry first listing) and offers a readiness wait
  that the step's view building calls (e.g. up to the plugin start timeout). Needs: tools view
  builder hook, host tracking, unit tests for both, then rerun MCP subtest.
- Verify cheaply first: run TestMCPPluginDirectory with a short sleep injected after e.add in a
  scratch copy of the runner (not committed) — if it passes, the race is confirmed.
- EXT-2: "no the turn's closing request within 2m0s" — not yet investigated.
- MEDIA-3: host converts a tiny file in 10–12s even warm/unconfined; runner's fixed 5s budget needs
  a warm LibreOffice (persistent soffice per slot) — product change, not started.
