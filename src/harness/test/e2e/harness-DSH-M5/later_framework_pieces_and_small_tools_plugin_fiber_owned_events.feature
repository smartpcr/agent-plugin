@story-harness:DSH-M5 @phase-later-framework-pieces-and-small-tools @stage-plugin-fiber-owned-events @setup-inline
Feature: Plugin fiber owned events
  Stage 2.5 (49.15, DH-D-EXT-9, C173): each plugin fiber has a bounded,
  non-blocking committed-event queue that tells a stalled plugin an events/gap
  instead of blocking the session; host/appendRecord carries the owner segment
  the host sets, never one the plugin names; and a plugin's subscription, feed
  and skill provider are owned by its fiber, so they end with it. Every
  scenario runs the real plugin.host Manager against the real stub plugin
  process (service:stub-plugin, built from wire/plugin/kit) and, for records,
  a temp home's embedded SQLite store (service:sqlite-embedded).

  Scenario: Stalled plugin gets a gap, session continues
    Given a plugin host with a session service over an in-memory store
    And the stub plugin "stub" in slow-consumer mode is running, subscribed to committed "plugin:writer/note" events
    And a live session whose first committed "plugin:writer/note" event the stub holds unread
    When the rest of twice the event queue bound of "plugin:writer/note" events are committed while the stub stalls
    Then every commit returned and the burst was dispatched while the stub stalled
    When the stub reads again and receives an events/gap
    And 3 more "plugin:writer/note" events are committed and the stub receives the last of them
    Then the stub received exactly one events/gap, naming the skipped range of the session
    And every committed event was either delivered or inside the gap, each once and in commit order
    And the gap ends before the events committed after the stall

  Scenario: Plugin records carry the host-set owner
    Given a plugin host with a session service over a temp home's SQLite store
    And the stub plugin "stub" is running, subscribed to committed "plugin:writer/note" events and answering each with record "seen" whose owner field names plugin "other"
    When a live session commits a "plugin:writer/note" event
    Then the stub's host/appendRecord naming owner "other" was accepted
    When the temp home's store is flushed and the session's records are read back from it
    Then the stored records include one of type "plugin:stub/seen"
    And every stored plugin record of "seen" carries the owner segment "stub" and none carries "other"

  Scenario: Skills vanish with the plugin
    Given a plugin host with a skill registry and a session service over an in-memory store
    And the stub plugin "stub" providing skill "deploy", subscribed to committed "plugin:writer/note" events, is running under its own fiber
    And a dependent of the plugin's fiber holds up that fiber's unload
    And the skill list contains "deploy"
    And the plugin's fiber holds its fiber watch, its committed-event subscription and its skill provider, and the root holds none of them
    And a live session commits a "plugin:writer/note" event that reaches the stub
    When the plugin is stopped by disposing its fiber
    Then the skill list no longer contains "deploy" while the dependent still unloads
    And the plugin's fiber keeps no subscription, fiber watch or skill provider while the dependent still unloads
    And an event committed now is dispatched to the session's listeners
    When the dependent finishes unloading
    Then the plugin's fiber has unloaded and keeps no effect
    And the skill list no longer contains "deploy"
    And no event committed after the stop reached the stub
    And no plugin is running and the root keeps no effect of the plugin
