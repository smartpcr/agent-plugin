## [impl] Feedback Dialog Redraw Repair on Main

### Feedback form redraw (P-281)

- B: `41b903a9321ae7e444add7d0d329c8366ed1e465` (`git merge-base <C> origin/main`)
- C: `4eb40841c9b9fdec2915e64efeb1a243f8775238` (pushed; the last commit of the branch that touches `src/harness`)
- Both sessions ran on Windows with go1.27.5, in one clean detached worktree of C outside the repository, from one detached script. Same environment but for `GOFLAGS`: `GOWORK=off`, `DSH_TEST_RECONNECT_SCALE=0.05`, `GOMAXPROCS=16`, processor affinity `0xFFFF` (16 of 32 cores).

#### Session (a): the repaired host

- Command: `go -C src/harness test -tags scenario -count=10 -timeout 30m -v -run '^(TestLaneFeedbackDialogSurvivesARedraw|TestLaneFeedbackDialogFitsItsWindow)$' ./internal/testkit/web`
- Start: 2026-12-30T19:32:31.6314294-08:00; elapsed: 00:02:08.6756428; exit code: 0
- `GOFLAGS=-p=16`
- `DSH_LANE_BIN` is unset
- `--- PASS`: 20; `--- FAIL`: 0; `--- SKIP`: 0
- 10 lines `feedback form served: hx-preserve=true` and no other `feedback form served:` line
- Host SHA-256 on all 20 `lane dsh:` lines: `68b4c2371daaad1e104cef02f2e7109dd7963e952a88e27e9820c682f6d03d90`
- SHA-256 of the `lane dsh:` lines (LF endings): `7c568a43ab0a8f95685643a2bee656b061989fbf8f77e5b6057182a8ac4bff19`
- SHA-256 of the log: `0d901621f1583b29b13ac6ac4da9e538fd0318b1fe8e1943330391abc7ab14aa`

#### Session (b): baseline (expected to fail)

- Command: `go -C src/harness test -tags scenario -count=3 -timeout 30m -v -run '^TestLaneFeedbackDialogSurvivesARedraw$' ./internal/testkit/web`
- Start: 2026-12-30T19:34:40.5564945-08:00; elapsed: 00:00:24.3550921; exit code: 1
- `GOFLAGS=-p=16 -overlay=E:\dsh-p281\overlay.json`
- `DSH_LANE_BIN` is unset
- `--- PASS`: 0; `--- FAIL`: 3; `--- SKIP`: 0
- 3 lines `feedback form served: hx-preserve=none` and no other `feedback form served:` line
- Failure line, the same in all 3 runs, at the first check after a redraw: `lane_notices_test.go:373: after a redraw of the header with a remark written the feedback form is {Open:false Text:lane feedback Attach:false Digest: Count: Sent:}, want {Open:true Text:lane feedback Attach:true Digest: Count: Sent:}`
- Host SHA-256 on all 3 `lane dsh:` lines: `9d3b8d856836e6fe1ac781b168b230281bee527d748204983f4679d2a5dc19c5` (not (a)'s)
- SHA-256 of the `lane dsh:` lines (LF endings): `940cfe92dd685f82f7d187ab4529f54ff5abf92b29340f06563a7c7c4ea8ebd1`
- SHA-256 of the log: `9d1b615527c3098f8b05987c84ea425d5afa9016a28ed86ddb01316c841d9b57`

Overlay file `E:\dsh-p281\overlay.json`; its replacement is the file's text at B (blob `17c7f53ccf84883713e7812fa1e1e5a819aa96b0`):

```json
{
  "Replace": {
    "E:\\dsh-p281\\c\\src\\harness\\internal\\ui\\feedbackui\\session.go": "E:\\dsh-p281\\session-at-B.go"
  }
}
```

#### Hosted run (c): `harness-browser-lane.yml`

- Attempt 1: run [52894595797](https://github.com/smartpcr/agent-plugin/actions/runs/52894595797), `workflow_dispatch`, head `4eb40841c9b9fdec2915e64efeb1a243f8775238` (C), conclusion `success`
  - `lane-linux` (*browser lane (ubuntu-latest)*): `success`, 2026-12-31T03:32:41Z to 03:51:48Z
  - `lane-windows` (*browser lane (windows-latest)*): `success`, 2026-12-31T03:32:38Z to 04:11:42Z
- Also started by the opening of this PR, attempt 1: run [52894598008](https://github.com/smartpcr/agent-plugin/actions/runs/52894598008), `pull_request`, head `4eb40841c9b9fdec2915e64efeb1a243f8775238` (C), conclusion `success`
  - `lane-linux` (*browser lane (ubuntu-latest)*): `success`, 2026-12-31T03:35:03Z to 03:58:02Z
  - `lane-windows` (*browser lane (windows-latest)*): `success`, 2026-12-31T03:32:38Z to 04:09:46Z
- No attempt failed and none was rerun.

No lane record covers this change (P-281 (7))
