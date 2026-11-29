@story-harness:DSH-M2-GAPS @phase-independent-product-fixes @stage-exec-owner-and-limits @setup-inline
Feature: Exec owner and limits
  The bash and pwsh tool results carry the tree owner that held the command's
  process tree and what that owner did with the configured resource caps
  (EXEC-1, EXEC-10). The caps are configured per dialect as `resources` and
  reach the spawn's subprocess.Spec as Limits.

  Scenario Outline: configured resources reach the spawn spec
    Given a bash.Config with resources <resources> and the fake process
    When the executor starts a command
    Then the subprocess.Spec the fake receives has Limits MemoryBytes <memory> and Processes <processes>
    And the outcome echoes the requested resources

    Examples:
      | resources                                   | memory    | processes |
      | {"memoryBytes": 268435456, "processes": 64} | 268435456 | 64        |
      | {}                                          | 0         | 0         |

  Scenario: negative resources refused
    Given a bash.Config with resources {"memoryBytes": -1}
    When Limits.Validate runs
    Then it fails with "shellexec/bad-limits"
    And building the bash and pwsh executors from that config fails with "shellexec/bad-limits"

  Scenario Outline: result reports owner and limits per rung
    Given the fake process reporting owner "<owner>" and limits state "<state>"
    And the dialect configured with resources {"memoryBytes": 268435456, "processes": 64}
    When the <tool> tool builds its result through the tool pipeline
    Then the JSON owner.kind is "<kind>"
    And the JSON limits.state is "<state>" with the requested values
    And the text has "owner: <kind>" and "limits: <state>" lines after "confinement:"

    Examples:
      | tool | owner         | kind          | state       |
      | bash | job-object    | job-object    | enforced    |
      | bash | control-group | cgroup        | partial     |
      | bash | process-group | process-group | unavailable |
      | bash | job-object    | job-object    | none        |
      | pwsh | job-object    | job-object    | enforced    |
      | pwsh | control-group | cgroup        | partial     |
      | pwsh | process-group | process-group | unavailable |
      | pwsh | control-group | cgroup        | none        |

  Scenario: real owner rung on the gate host
    Given a real shell on the gate host started through world/subprocess with resources {"memoryBytes": 1073741824, "processes": 64}
    When the command finishes
    Then the result reports the gate host's owner rung and limit state
    And the text ends with the owner and limits lines
