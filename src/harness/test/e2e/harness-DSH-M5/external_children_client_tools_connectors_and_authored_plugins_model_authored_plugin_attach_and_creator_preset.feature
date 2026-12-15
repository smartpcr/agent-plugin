@story-harness:DSH-M5 @phase-external-children-client-tools-connectors-and-authored-plugins @stage-model-authored-plugin-attach-and-creator-preset @setup-inline
Feature: Model-authored plugin attach and the creator preset
  A creator-preset session writes a plugin and attaches it through
  plugin_manager after the owner's consent. The attachment lives in that
  session only. It never writes config, the base layer owns the one
  plugin.host (P-25), modelAuthored off refuses it before any consent or copy
  (P-29), and a resume never restores it (P-30).

  Scenario: Attach leaves the profile unchanged
    Given a temp home whose profile file holds the committed before-golden and no plugin was ever installed
    And a model-written stub plugin in a scratch dir
    And a creator-preset session and another session on a host over the composed config service
    When the owner consents and plugin_manager attach runs for the creator-preset session
    Then the attach succeeds after exactly one consent
    And the stub's tool is declared in that session only
    And the attach applied no config edit
    And the profile file bytes equal the before-golden

  Scenario: Attach with no plugin installed (P-25)
    Given a fresh temp home on a base-stacked profile with no writable-layer plugin entries
    And a model-written stub plugin in a scratch dir
    And a creator-preset session and another session on a host over the composed config service
    When the composed tree is read
    Then the tree holds exactly one plugin.host, at plugins/plugin.host owned by the base layer
    When the owner consents and plugin_manager attach runs for the creator-preset session
    Then the attach succeeds after exactly one consent
    And the writable layer file still has no entry

  Scenario: First install joins the base plugin group (P-25)
    Given a fresh temp home on a base-stacked profile
    And testkit/stubplugin in a plugin dir, inspected by the real dsh plugin inspect
    When dsh plugin add installs testkit/stubplugin
    Then the writable layer inserts only boot.plugins.tool and plugin.entry@stub into the group plugins
    And composition reports no "insert: entry ... already exists" issue
    And the composed tree still holds exactly one plugin.host, owned by the base layer

  Scenario: Headless refuses attach
    Given a headless host on a fresh temp home, with no owner to answer
    And a model-written stub plugin in a scratch dir
    And a creator-preset session and another session on a host over the composed config service
    When plugin_manager attach is called for the creator-preset session
    Then it fails "plugin/consent-unavailable"
    And no copy is made under the home
    And the session log has no plugin-host/attached

  Scenario: Attach off refuses before consent and copy (P-29)
    Given a fresh temp home on a base-stacked profile with testkit/stubplugin installed
    And the host booted on that home, with a creator-preset session and a fake owner answerer
    And the installed stub is running
    When the writable layer merges "modelAuthored: off" into "plugins:plugin.host"
    And plugin_manager attach is then called on a scratch plugin dir
    Then the installed stub keeps its process id
    And the attach fails "plugin/model-authored-off"
    And the answerer was asked nothing
    And "<home>/plugins/attached" holds nothing
    And the session log has no plugin-host/attached

  Scenario: `modelAuthored` accepts only ask or off (P-29)
    Given plugin.host loaded in a test tree
    When its config is empty, "{modelAuthored: off}" or "{modelAuthored: maybe}"
    Then the empty config resolves modelAuthored to "ask"
    And "{modelAuthored: off}" resolves it to "off"
    And "{modelAuthored: maybe}" fails the load with an error naming "modelAuthored"
    And the failed load provides no plugin.Service

  Scenario: Resume does not restore an attached plugin (P-30)
    Given a real "dsh --profile sdk" on a temp home with a scripted loopback model provider
    And its creator-preset session attached the stub plugin after an "allowed-once" consent
    And the history holds plugin-host/attached and the provider's next request declared the stub's tool
    When the host is killed
    And a second host on the same home resumes the session and is prompted
    Then the history holds exactly one plugin-host/detached with reason "not-restored" for the stub
    And the resumed request declares no stub tool
    And the plugin_manager list result shows no attachment
    When the session is closed with session/close and resumed again on that host
    Then the reactivation appends no further plugin-host/detached

  Scenario: Creator preset composition
    Given the shipped creator.yml
    When it is composed
    Then the entry list equals testdata/creator.golden
    And it is the standard preset plus boot.plugins.tool and harness-docs
