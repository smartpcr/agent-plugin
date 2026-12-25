# chromedp: Go specification

> **Status: built in part.** `internal/x/browsercdp` uses the library in the product. Upstream
> has no counterpart: its browser use goes through Node servers. This document answers risk R-3 of the
> M5 implementation plan (chromedp was accepted for tests only, [playwright.md](playwright.md)
> DH-ADR-PLAYWRIGHT-1).

| | |
|---|---|
| **Library ID** | `DH-LIB-CHROMEDP` |
| **Upstream unit** | none; the Go-side driver of DH-D-XCUA-2 (C204) |
| **Kind** | runtime (default-off component) and test-only (browser lane) |
| **Used by** | `internal/x/browsercdp`, `internal/testkit/browser`; no other package (archtest M5 rule 4) |
| **Go choice** | `github.com/chromedp/chromedp` v0.24.0 with `github.com/chromedp/cdproto` v0.160.1, both MIT |
| **Related areas** | [x-cua-browser-voice.md](../areas/x-cua-browser-voice.md), [document-browser-computer.md](../areas/document-browser-computer.md) |

## 1. What it is and why the harness needs it

chromedp speaks the Chrome DevTools Protocol (CDP) from Go. The `cdp` provider needs it to drive the
installed Chrome without Node: it routes sessions, matches replies to commands and carries typed
protocol messages.

## 2. How the harness uses it

- **Transport.** `NewBrowserTransport` over `NewPipeConn`: `browsercdp/launch` starts Chrome through
  `world/subprocess` with `--remote-debugging-pipe` and inherited handles, and chromedp gets only the
  two pipe ends. Its own allocator, which starts processes and can open a port, is not used for a
  launched browser. `launch` itself does not import chromedp.
- **Calls.** `CallBrowser` for browser-level commands, `Call` and `Listen` for each tab. Its
  high-level actions (selectors, waits) are not used.
- **Attach mode.** `remote.NewAllocator` connects to the operator's configured endpoint.

## 3. Requirements

| Req ID | Requirement |
|---|---|
| `DH-LIB-CHROMEDP-R1` | A launched browser is driven over an inherited pipe on every platform; no debugging port is opened |
| `DH-LIB-CHROMEDP-R2` | Every top-level document request, redirects and new windows included, can be held until the guard answers |
| `DH-LIB-CHROMEDP-R3` | The library starts and ends no process of its own for a launched browser |

## 4. Behaviour found on Chrome 159, Windows

- `Fetch.enable` on the browser target pauses redirects, frames and a new window's first request.
- Chrome suspends a page's session while a navigation of that page is paused. A command sent to the
  page then waits for the guard, so the provider never needs one to decide that request.
- A paused request names its frame but not the tab the frame is in. `DOM.getFrameOwner` on a tab tells: it
  fails with `Frame with the given id was not found` only for a frame of another page, and it knows
  cross-site frames and those nested in them.
- `Page.frameRequestedNavigation` gives the reason for a navigation in the same tab. A new window is
  reported by `Page.windowOpen` only, without saying whether a link or a form asked for it, and a
  `noopener` window's target names no opener. A request that nothing explains counts as a form.
- `Input.dispatchMouseEvent` of type `mouseWheel` requires both deltas, but the typed parameters drop a
  zero; the provider sends that one command untyped.
- The first call on a target ties the target's life to that call's context, so attaching uses a timer
  and not a deadline.

## 5. Limits

- In attach mode the download refusal covers the whole browser until the session closes, because the
  protocol sets it per browser.
- In attach mode a frame's document is held to the address rules when the frame is in one of the session's
  tabs, and left alone in the user's. While a tab of the session does not say within two seconds whether a
  frame is its own, the frame counts as the session's, so a private address framed in a user's tab can be
  refused then.
- A cross-site frame's content is not in a snapshot; it is only checked for credential fields, and one
  that cannot be read counts as having one.
- A form inside a closed shadow root, or a script's `window.open` to another origin, counts as a form.

## 6. Risks

chromedp is before v1.0, so an update can break the API: both modules stay pinned together, and an
update is made only with the conformance suite passing on the browser lane.

## 7. Verification

`TestConformance`, `TestGuardSeesInitiatorAndForm`, `TestFramesOfAnAttachedBrowser`,
`TestCredentialFields`, `TestInput` and `TestTabs` in `internal/x/browsercdp` run against an installed
Chrome (`DSH_BROWSER`, else the stable one) and skip without one. Rule 9 and M5 rule 4 in `internal/archtest` hold who may import the library.
