@story-harness:DSH-M4 @phase-connectors-plugins-credentials-and-operations @stage-python-sdk-and-acceptance-wheel @setup-inline
Feature: Python SDK and acceptance wheel
  The Python client module is generated from the protocol schema, and the wheel
  writer packs the dsh binary into a deterministic wheel that installs and runs
  on the lane's CPython.

  # TC-25, DH-T-PYSDK-7 -- proof: golden
  Scenario: Generated Python stable
    Given the committed protocol schema
    When the Python generator runs
    Then the generated module equals "testdata/pysdk/wire.py.golden"
    And the generated module equals the committed Python client module
    And every schema method, type and error code appears in the generated module

  # DH-T-PYSDK-12 -- proof: service:python-runtime
  Scenario: Wheel installs and runs on lane Python
    Given the lane Python passes the "python -m pip --version" preflight
    And a dsh binary built for this host with version "9.8.7"
    When the wheel writer builds the wheel into a temporary folder
    And the wheel is installed with pip into a temporary venv
    And verify_runtime() runs in the venv
    Then the bundled dsh reports version "9.8.7"
    And the venv's dsh console command prints version "9.8.7"
    And a preflight against a missing interpreter fails the row

  # DH-T-PYSDK-9, DH-T-PYSDK-10 -- proof: service:tempfs
  Scenario: Wheel bytes deterministic
    Given a linux_amd64 dsh binary and version "v1.2.3-rc.4"
    When the wheel writer runs twice into separate temporary folders
    Then both wheels have the same SHA-256
    And the reported SHA-256 matches the bytes on disk
    And both wheels pass the writer's own verification
