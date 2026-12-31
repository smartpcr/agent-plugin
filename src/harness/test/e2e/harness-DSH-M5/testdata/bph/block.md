## [impl] Browser Press Helper Redraw Repair on Main

### Browser press helper (P-282)

- C: `36e470c6455c6d9e533aa0790e147920dca72def` (pushed; the last commit of the branch that touches `src/harness` outside the e2e files)
- Both sessions ran on Windows with go1.27.5, in one clean detached worktree of C outside the repository, from one detached script, with `GOWORK=off`, `GOFLAGS=-p=16`, `GOMAXPROCS=16` and processor affinity `0xFFFF` (16 of 32 cores).
- The counts are of top-level lines; a subtest's result line is indented and counted apart.

#### Session (a): the repaired helper

- Command: `go -C src/harness test -tags scenario -count=10 -timeout 30m -v -run '^(TestPressFindsANodeARedrawMoved|TestPressRepeatsNoOtherError)$' ./internal/testkit/browser`
- Start: 2026-12-30T22:08:14.0919910-08:00; elapsed: 00:01:20.9516335; exit code: 0
- `--- PASS`: 20; `--- FAIL`: 0; `--- SKIP`: 0 (subtests: 80 passed, 0 failed)
- SHA-256 of the log: `1e4bbb388970bef91b683b628047f0a177b4a62b116059815e4cd9783ae59c46`

#### Session (b): without the repair (expected to fail)

- Command: `go -C src/harness test -tags scenario -count=3 -timeout 30m -v -run '^TestPressFindsANodeARedrawMoved$' -overlay=E:\dsh-p282\overlay.json ./internal/testkit/browser`
- Start: 2026-12-30T22:09:35.3249308-08:00; elapsed: 00:00:18.3772634; exit code: 1
- `--- PASS`: 0; `--- FAIL`: 3; `--- SKIP`: 0 (subtests: 0 passed, 24 failed)
- SHA-256 of the log: `7ea64d9f011a0a7b6ec366957343e52e5d50b2e7fea1be9a57c869216e7df6cf`

Failure lines of (b), each with the number of runs that gave it; every one of the 24 subtest results holds `Could not find node with given id (-32000)`:

```text
3x TestPressFindsANodeARedrawMoved/moved/Click: browser_chromium_test.go:437: Click: Could not find node with given id (-32000)
3x TestPressFindsANodeARedrawMoved/moved/MiddleClick: browser_chromium_test.go:437: MiddleClick: Could not find node with given id (-32000)
3x TestPressFindsANodeARedrawMoved/moved/RightClick: browser_chromium_test.go:437: RightClick: Could not find node with given id (-32000)
3x TestPressFindsANodeARedrawMoved/moved/SendKeys: browser_chromium_test.go:437: SendKeys: Could not find node with given id (-32000)
3x TestPressFindsANodeARedrawMoved/replaced/Click: browser_chromium_test.go:437: Click: Could not find node with given id (-32000)
3x TestPressFindsANodeARedrawMoved/replaced/MiddleClick: browser_chromium_test.go:437: MiddleClick: Could not find node with given id (-32000)
3x TestPressFindsANodeARedrawMoved/replaced/RightClick: browser_chromium_test.go:437: RightClick: Could not find node with given id (-32000)
3x TestPressFindsANodeARedrawMoved/replaced/SendKeys: browser_chromium_test.go:437: SendKeys: Could not find node with given id (-32000)
```

Overlay: `browser.go` at C against the overlay's copy. The only change makes the condition of P-282 (2) false.

```diff
diff --git "a/E:\\dsh-p282\\c\\src\\harness\\internal\\testkit\\browser\\browser.go" "b/E:\\dsh-p282\\browser-without-repair.go"
index ed0bde833..9f75e9b19 100644
--- "a/E:\\dsh-p282\\c\\src\\harness\\internal\\testkit\\browser\\browser.go"
+++ "b/E:\\dsh-p282\\browser-without-repair.go"
@@ -491,7 +491,7 @@ const pressBound = 10 * time.Second
 // Other DevTools errors share the code, so the message counts too.
 func nodeLost(err error) bool {
 	var e *cdproto.Error
-	return errors.As(err, &e) && e.Code == -32000 && e.Message == "Could not find node with given id"
+	return false && errors.As(err, &e) && e.Code == -32000 && e.Message == "Could not find node with given id"
 }
 
 // pressAgain runs try, which finds sel and presses it, and runs it again while
```

#### chromedp v0.24.0 (cdproto v0.160.1)

`SendKeys` has the repair: the error can only come before the first key.

`SendKeys` either makes one call for a file input, or calls `KeyEventNode`:

```go
// query.go, lines 1304 to 1306
		if n.NodeName == "INPUT" && typ == "file" {
			_, err := cdp.Call(ctx, t, dom.SetFileInputFiles, dom.SetFileInputFilesParams{Files: []string{v}, NodeID: n.NodeID})
			return err
// query.go, line 1309
		_, err = KeyEventNode(n, v)(ctx, t)
```

`KeyEventNode` names the node only in `dom.Focus`, before any key; `KeyEvent` sends `Input.dispatchKeyEvent`, which names no node:

```go
// input.go, lines 247 to 249
		if _, err := cdp.Call(ctx, t, dom.Focus, dom.FocusParams{NodeID: n.NodeID}); err != nil {
			return err
		}
// input.go, lines 251 to 252
		_, err := KeyEvent(keys, opts...)(ctx, t)
		return err
```

`MouseClickNode` names the node only while it computes the point; the press itself goes to coordinates:

```go
// input.go, lines 81 to 87
		x, y, err := nodeCenter(ctx, t, n)
		if err != nil {
			return err
		}

		_, err = MouseClickXY(x, y, opts...)(ctx, t)
		return err
// input.go, line 94
	if _, err := cdp.Call(ctx, t, dom.ScrollIntoViewIfNeeded, dom.ScrollIntoViewIfNeededParams{NodeID: n.NodeID}); err != nil {
// input.go, line 103
	res, err := cdp.Call(ctx, t, dom.GetContentQuads, dom.GetContentQuadsParams{NodeID: n.NodeID})
```

#### Hosted run (c): `harness-browser-lane.yml`

- Run [52913497159](https://github.com/smartpcr/agent-plugin/actions/runs/52913497159), `workflow_dispatch`, attempt 1: head `930addccae03c0cd388b2a6db9eed662f397fd4c` (Forge's clean merge of `main` on top of C), conclusion `success`
  - *browser lane (ubuntu-latest)*: `success`, 2026-12-31T06:09:01Z to 2026-12-31T06:32:20Z
  - *browser lane (windows-latest)*: `success`, 2026-12-31T06:10:01Z to 2026-12-31T06:49:08Z
- Run [52913498325](https://github.com/smartpcr/agent-plugin/actions/runs/52913498325), `pull_request`, attempt 1: head `930addccae03c0cd388b2a6db9eed662f397fd4c` (Forge's clean merge of `main` on top of C), conclusion `success`
  - *browser lane (windows-latest)*: `success`, 2026-12-31T06:08:19Z to 2026-12-31T06:44:47Z
  - *browser lane (ubuntu-latest)*: `success`, 2026-12-31T06:09:17Z to 2026-12-31T06:28:07Z
- No attempt failed and none was rerun.
- Forge has since merged `main` `763daeadddb7d230194b7caeeae7f24c240d6a0b` (#1066, plan text only) into the branch as `7c70fe6a47b0516a5da63ba8bcc816817d3ddad2`; `src/harness` is the same at both heads, and C is unchanged. That push started run [52918776490](https://github.com/smartpcr/agent-plugin/actions/runs/52918776490) (`pull_request`), which had not ended when this block was written and is not part of this proof.

No lane record covers this change (P-282 (6))
