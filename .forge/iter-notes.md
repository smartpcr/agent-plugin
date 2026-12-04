## Iteration 17 — EXT approvals, MEDIA-2 store, MEDIA-3 workload, --no-open (e47466bd)

- EXT runner (pin 3.1/4.1): extHost.turn now answers every approval asked during the turn with
  allowed-once (boot3TurnPolling poll hook). 82750afb is NOT reverted (pin 4.1).
- MEDIA-2: cpoMediaLayer mounts storage.attachments (render needs the store).
- MEDIA-3: 50000 rows x 4 SUMPRODUCT column scans (100000 x 1 crashed soffice 0xC0000409 at ~86s).
  Unverified whether this outlasts 90s without crashing; see gate-iter17.log.
- Product (pin 3.4): boot/steps.go launcherOps merges host.launch {open:false} for `web --no-open`;
  test TestWebNoOpenTurnsLaunchOpenOff (boot/replay_launcher_test.go).
- Gate (MCP + Office subtests) on e47466bd: session files/gate-iter17.log; .forge/waiting.json.
- Pre-existing failure (not mine, fails on stash): boot TestFiveProfilesRunAsProcessesAndExitCleanly/sdk.

NEXT (in order):
1. Pin 3.3: in wire/plugin/host/bridge.go declare.Run, map jsonrpc.HasReason(err, jsonrpc.ReasonClosed)
   (src/sdk/jsonrpc) to a tools.Error whose text carries plugin.ReasonConnectionClosed + "outcome
   unknown". Test: no invoke helper exists in host tests; build one (registry Resolve + decl Run with
   tools.Run{CallID, Agent}) and kill the stub mid-call (stubplugin Nested host tool that blocks +
   ExitAfter). Then EXT-2 step (2) "no new ext2a process within 1m10s" — investigate restart.
2. Pin 4.3: end the MCP start mark after Bridge.sync's swap/RegisterSet (not at fleet connected), with a
   unit test delaying Bridge.loop.
3. Pin 4.4: plugin_manager listing lacks "confinement" for the native plugin on Windows (EXT-1 step 4).
4. MEDIA-2: pptx exit 1 / CSV no output — dump the host log's "office: LibreOffice failed" tails into
   the runner failure (none appear in the gate log today) before touching the deck; partial-enforcement
   reporting plumbing (soffice Confinement -> Result -> tools report).
5. MEDIA no-soffice check only runs after rows pass (godog skips later steps).
