@story-harness:DSH-M3 @phase-dh-s-20-ui-shell-and-design-system @stage-asset-tree-stream-script-and-connection-state @setup-compose
Feature: Asset tree, stream script and connection state
  Stage 3.3 of DH-S-20: ui.assets (C68, DH-D-UICORE-3) -- the embedded asset tree
  and its manifest, the stream script's reconnect plan (F5) and the #ui-state
  connection indicator. The manifest, plan and goldens are proven in-process; the
  stream script runs in a real headless Chromium (DSH_BROWSER, preflight first)
  against the real page, host/assets and host/stream hub served by an in-test
  httptest server behind a fault handler that counts and ends stream requests.

  # TC-14a [proof: in-process; deps: none -- embed.FS]
  Scenario: Manifest covers the tree
    Given the embedded asset tree
    When the manifest test walks it
    Then every file has exactly one manifest row with matching hash and size and a licence
    And the htmx row reads version "2.0.11"

  # F5 [proof: in-process; deps: none]
  Scenario: Reconnect gives up after the limit
    Given web.Config.ReconnectGiveUp is 8
    When assets.ReconnectPlan(8) is computed and the shell is rendered
    Then the plan is exactly "1s 2s 4s 8s 16s 30s 30s 30s"
    And the shell's data-reconnect-delays attribute lists them in that order
    And data-reconnect-give-up reads "8"

  # F5; DH-E-UICORE-2 step 7 [proof: service:chromium; deps: provided via DSH_BROWSER, preflight first]
  Scenario: Exhausted retries reach stalled in a browser
    Given the Chromium preflight passes
    And the session page and the stream hub served behind a fault server that ends every stream at once
    And ReconnectGiveUp is 8 and the delay plan is scaled by DSH_TEST_RECONNECT_SCALE "0.01"
    When Chromium loads the session page
    Then #ui-state reads "stalled" after exactly 9 stream requests
    And the stalled label reads "not live, reload"
    And no further stream request arrives in the next 5 seconds
    When the user clicks "try again"
    Then exactly 10 stream requests have been made and #ui-state still reads "stalled"
    When the fault is removed and the user clicks "try again"
    Then #ui-state reads "live"
    And new session events arrive with no gap in event ids

  # TC-08g [proof: golden: internal/ui/assets/testdata/state-*.golden]
  Scenario Outline: Connection states rendered without script
    Given the #ui-state indicator in state "<state>"
    When it is rendered in en and zh
    Then it equals the committed golden "state-<state>"
    And only the "<state>" label is shown, reading "<en>" in en and "<zh>" in zh
    And the "try again" button is shown only when the state is stalled

    Examples:
      | state        | en                                 | zh                         |
      | connecting   | connecting                         | 正在连接                   |
      | live         | live                               | 实时                       |
      | reconnecting | reconnecting                       | 正在重新连接               |
      | stalled      | not live, reload                   | 未连接，请重新加载         |
      | parked       | paused until you return to this tab | 已暂停，回到此标签页时继续 |
      | reset        | catching up                        | 正在同步                   |
      | offline      | offline, waiting for the network   | 离线，等待网络恢复         |
      | stopped      | stopped                            | 已停止                     |
