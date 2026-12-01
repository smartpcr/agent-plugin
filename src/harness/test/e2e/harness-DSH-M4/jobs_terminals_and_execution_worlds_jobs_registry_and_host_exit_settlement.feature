@story-harness:DSH-M4 @phase-jobs-terminals-and-execution-worlds @stage-jobs-registry-and-host-exit-settlement @setup-inline
Feature: Jobs registry and host exit settlement
  The in-process jobs registry keeps each job's output in a bounded ring with a
  two-phase model cursor, tells the owner once when a job finishes, and a job
  left open by a killed host is settled once with host-exit when the home is
  reopened (DH-D-JOBS-1, DH-D-JOBS-2, DH-D-JOBS-3).

  # proof: in-process
  Scenario: Chunk ring stays bounded
    Given a jobs registry whose ring retains 64 KiB
    And a running job owned by the session "s-ring"
    When the job writes 5 MiB in 4 KiB chunks while a reader peeks and commits every 160 KiB
    Then the ring never retained more than 64 KiB
    And the live heap never grew by more than the ring's 64 KiB while the job wrote
    And the lagging reader was told of dropped ranges with a gap marker
    And no committed byte was returned twice
    And a second commit of the same token is refused as stale
    And every written byte was either read or reported in a gap

  # proof: service:dsh-process (testkit/launcher build of ./cmd/dsh, temp home, modernc SQLite)
  Scenario: Host kill settles the job end
    Given a dsh process on a temp home running a 60-second job
    When the process is killed
    Then the session log holds the job's start and no end event
    When a new dsh process opens the home and resumes the session
    Then the session log holds the job's start and exactly one end event with reason "host-exit"
    When another dsh process opens the home and resumes the session
    Then the session log still holds exactly one end event for the job

  # proof: in-process
  Scenario: Model notified on job finish
    Given a jobs registry with a fake clock and job-finished notices on
    And an agent for the session "s-note"
    And a job of that agent that writes "built ok" and finishes
    When the driver's next turn starts
    Then exactly one "job-finished" inbox message for that job id is delivered
    And the notice carries the job's output inline
    And the job's output is committed once the notice is claimed
