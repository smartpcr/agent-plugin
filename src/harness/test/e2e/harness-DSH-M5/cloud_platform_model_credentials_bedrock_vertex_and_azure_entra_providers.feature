@story-harness:DSH-M5 @phase-cloud-platform-model-credentials @stage-bedrock-vertex-and-azure-entra-providers @setup-inline
Feature: Bedrock Vertex and Azure Entra Providers
  Stage 4.2 adds the tagged Bedrock, Vertex and Azure Entra model providers. Their
  credential chains send every request through egress under the model-request kind,
  to origins listed in the gate configuration, and refuse missing credentials before
  any I/O. The behavioural scenarios run the stage's named tests under their build
  tags and check the untagged packages in process. The lane-proof scenarios read
  PR #766 live with gh and run git on a checkout of its head.

  Scenario: Bedrock request is SigV4-signed with chain credentials
    Given cloudcred serving STS and a fake Bedrock that refuses a tampered SigV4 signature
    When a tagged Bedrock turn runs with credentials from the fake chain
    Then the fake accepts the signature and the stream yields the scripted reply

  Scenario: Missing credential fails before I/O
    Given an empty credential chain and a request trap
    When a Vertex turn starts
    Then it fails llm/missing-credential and the trap recorded zero requests

  Scenario: Entra refresh happens once across processes
    Given two dsh processes sharing a temp home and cloudcred issuing an expiring Entra token
    When both refresh at once
    Then cloudcred saw exactly one token request and both use the same token

  Scenario: Credential-chain requests go through egress
    Given cloudcred serving STS, the Entra token endpoint and a Google token endpoint with each origin listed under model-request
    When one turn runs on each of the Bedrock, Vertex and Azure routes
    Then every request cloudcred received was observed by egress under model-request with one credential client handed per authorized origin

  Scenario: Unauthorized credential origin and the metadata source are refused before I/O
    Given cloudcred and an Observe hook recording every request
    When a Bedrock turn runs with its STS origin unlisted and a Vertex turn runs with only the metadata source
    Then the Bedrock turn fails sharing/origin-not-allowed, the Vertex turn fails llm/missing-credential naming the metadata source, and neither made a request

  Scenario: Listed model-request origins get permits and lose them
    Given a gate with model-request enabled, an endpoint set and one listed loopback origin
    When PermitTo asks for the listed origin, an unlisted origin, and the listed origin again under each configuration change
    Then the listed origin gets a permit to itself, the unlisted one is refused, each withdrawal ends the live permit, an endpoint change does not, MCP stays not-per-origin and the web-fetch tests pass unchanged

  Scenario: The sender registry golden is unchanged by listed model-request origins (M5-TC-07)
    Given E as the Stage 4.2 lanes block names it
    When the committed senders golden test runs with the workspace off
    Then the rendered table equals the 13-row golden and no commit of this stage re-recorded it

  Scenario: No sign-in component in the catalogue
    Given the composed component catalogue of every build tag
    When the catalogue golden test runs untagged and under each provider tag
    Then it equals testdata/catalogue.golden and names no sign-in flow, callback route or account credential kind

  Scenario: Each tagged list holds only its own cloud SDK
    Given HEAD with the three provider packages
    When go list -deps ./cmd/dsh runs with dsh_bedrock, dsh_vertex and dsh_azure in turn
    Then each tagged list holds only its own vendor's cloud modules, each imported only from its provider package

  Scenario: The default build links no cloud vendor module (M5-TC-14 golden)
    Given E as the Stage 4.2 lanes block names it
    When the default-build modcheck tests run with the workspace off
    Then both pass, the golden holds only its header line and exactly one commit of this stage recorded it

  Scenario: Stage 4.2's branch changes no tools/ path once Stage 4.3 is on it (P-127)
    Given the live PR #766 description and a full-history checkout of its head
    When the P-127 git commands run on that head
    Then S43 is on the head, the branch and every commit after M43 change no tools/ path, S43 added only the two modcheck files, and the lanes block names S43, M43, the empty diff and S44

  Scenario: Both lanes prove Stage 4.2 on the head holding Stage 3.12's repairs (P-74, P-163)
    Given the live PR #766 description and a full-history checkout of its head
    When the commit chain from S through M and E to the head and E's lane records are read
    Then M brings S as a clean merge, E is G, every commit after E is a clean merge, one of PR #766's seven review-crew fixes (P-182), an evidence commit or a listed coverage fix, and E's lane files and coverage passes meet the tries-ended reading

  Scenario: E holds no stale soffice entry and its records show the package's figure (P-96)
    Given the live PR #766 description and a full-history checkout of its head
    When the soffice entry, (m) and the Main repairs, Lanes end and Lock refusals blocks are read
    Then E holds no soffice entry, (m) is the one-line deletion on E's history, the figure is moved to Stage 17.1 and the three old refusals are not counted for E

  Scenario: E holds Stage 3.9's repair and passed Forge's gates; the red gate on (m) counts for nothing (P-102)
    Given the live PR #766 description and a full-history checkout of its head
    When S9, E and each first-parent commit from (m) to E are read
    Then S9 and (m) are on E, E is G, every merge is listed ungated, every evidence commit is listed as a log commit, E's gates are recorded green and no stage commit changed tools/ or the endpoint package

  Scenario: G a88ed931 is superseded by the one P-142 candidate, whose raw-log lines were recorded when it was read (P-142)
    Given the live PR #766 description and a full-history checkout of its head
    When G2 and E's evidence base lines and the runs files are read
    Then G2 adds only the P-142 base line above Steps, G has only its gatetest log, the block lists G superseded and E's one green run, and E's gatetest log passed

  Scenario: Launch 3's reading stands with its deviation recorded (P-175)
    Given the live PR #766 comments and description with the pinned evidence of P-175
    When every comment is listed and each pinned comment's digest is computed
    Then the pinned comments are unchanged, their rounds and blocks meet (d1) to (d4), no later launch exists without its reason or after the merged PR's V, and L's gates claim no pass

  Scenario: L of launch 3 is in the PR head's history (P-175 (4))
    Given a full-history checkout of PR #766's head with origin/main fetched
    When L's ancestry and diff are read and each first-parent commit after dc6e4ff6 is classed
    Then L is on the head, its diff lists only test files, and the first commit that is not a clean Forge merge is reported as V, which for the merged PR is ae15d94f with the seven review-crew fixes after it
