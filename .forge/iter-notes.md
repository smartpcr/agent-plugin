## Iteration 15 — plugin tool readiness wait (82750afb)

- Implemented the planned product change: `tools.Starter` (optional face of tools.Service) and
  `core.Config.StartWait` (default 30s). `registry.Resolve` waits while any start mark is open,
  bounded by StartWait and the ctx. Plugin host marks starts: native in `Manager.Run` (ended on the
  first non-starting OnChange, after `bridge.change` filed the tools, or on fail/dispose); MCP in
  `runMCP` (ended in `mcpEntry.publish` at the first status other than starting/closed, or quit).
- Tests: `internal/tools/core/starting_test.go` (waits then sees the tool; bound; ctx cancel).
  `go test -race ./internal/tools/core/ ./internal/wire/plugin/...` green.
- MCP gate on 82750afb: session files/gate-iter15.log (see result in summary).
- Still open: EXT-2 closing-request timeout; MEDIA-2 (image model, pptx exit 1, partial-enforcement
  report); MEDIA-3 needs a warm/persistent soffice (5s budget vs 10–12s cold on this host).
- Risk to watch: a mark only ends on a settled status; a plugin stuck in `starting` delays every
  step up to 30s (bounded). Restarts do not re-mark.

## Gate result on 82750afb (files/gate-iter15.log, 560s, FAIL)
- EXT-1, EXT-2, EXT-4 now all fail "no the turn's closing request within 2m0s" (EXT-1/4 previously
  got tools/not-started). Suspect: a start mark that never ends (each Resolve then waits the full
  30s StartWait) or Resolve called under a lock the plugin's RegisterSet->tools.Changed listener needs.
- NEXT: manual host repro with a debug log of Starting/done and Resolve wait durations; check whether
  Resolve's caller (agent/driver/toolset.go) holds a session lock; consider ending marks per-plugin
  from bridge.publish directly, and skipping the wait for scopes the plugin does not serve.
- If not resolved quickly, revert 82750afb's host wiring (keep core mechanism + tests).
