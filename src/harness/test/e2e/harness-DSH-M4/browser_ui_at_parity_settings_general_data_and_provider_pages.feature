@story-harness:DSH-M4 @phase-browser-ui-at-parity @stage-settings-general-data-and-provider-pages @setup-inline
Feature: Settings General, Data sharing and Provider pages
  The settings pages drawn by ui/settings -- General, Live, Data sharing and
  Providers -- equal the goldens the stage committed under
  internal/ui/settings/testdata in every language, and the General section
  carries the appearance controls, which post to the appearance route (TC-32).

  A real dsh web, built with the testhook tag, on a scratch home whose secret
  store keeps its data key in the fake keychain seam: a provider and its key
  added through the settings page's routes leave only a secret reference in
  the settings layer, and the key resolves back through the secret wrapper
  over the fake keychain (DH-D-UISET-4).

  In Chromium from DSH_BROWSER, else the machine's Chrome, two tabs on the Live
  settings page: a setting saved in one tab redraws in the other over the live
  stream without a reload (TC-32 browser half). A failed browser preflight
  fails the scenario, never skips it.

  Scenario: Settings pages render stable
    Given the settings pages drawn by ui/settings in every language
    When each settings page is rendered
    Then the "general", "live", "sharing" and "providers" pages each equal their committed golden in "internal/ui/settings/testdata"
    And the General section contains the appearance controls posting to "/ui/appearance"

  Scenario: Provider key stored through the keychain wrapper
    Given dsh web on a temp home with the fake keychain
    When a provider "work" and its key are added via the page API
    Then the providers page showed model requests off and adding disabled on the fresh home
    And the provider was saved and its key shown as set
    And the settings layer stores only the secret reference "secret://work/api-key" with the provider's route
    And no file of the home and no answer of the page carries the key
    And the secret store's data key is the only item of the fake keychain
    And the key round-trips through the secret wrapper over the fake keychain

  Scenario: Live edit in Chromium
    Given Chromium from DSH_BROWSER, else the machine's Chrome, passes the browser preflight
    And dsh web with two browser tabs on the Live settings page
    When a setting is edited and saved in tab A while tab B holds a draft of it
    Then tab A shows its own save without a conflict
    And tab B shows tab A's value live without a reload
    And tab B keeps its draft marked as a conflict naming tab A's value
    And the host fired no tripwire
