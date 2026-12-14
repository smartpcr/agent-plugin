@story-harness:DSH-M5 @phase-m5-entry-and-gate-scaffolding @stage-m5-architecture-rules-and-default-off-composition @setup-inline
Feature: M5 architecture rules and default-off composition (harness:DSH-M5 Stage 1.3)
  C242 rule 7 allows subprocess.Spec{Detach: true} only in host/launch,
  host/openpath and the two test packages; rule 4 keeps chromedp, zstd and each
  cloud SDK behind its named importers in every build tag's graph; every shipped
  profile composes to its committed entry list with no experimental, cloud or web
  translation entry; the default dsh build links no cloud SDK; the surface reader,
  the run-time routes of live web boots and the built archcheck feed the surface
  rules 5, 6, 9 and 10, refusing every input a reader that found nothing could
  produce; and both lanes are recorded on the stage's final evidence commit.

  # proof: in-process; deps: none -- archtest.Detaches over an fstest.MapFS built in the test
  Scenario: Detach outside the allow-list rejected
    Given an in-memory harness tree where "internal/x/oar" sets "Detach: true" on a subprocess.Spec
    And "internal/host/openpath" sets "Detach: true" on a subprocess.Spec too
    When rule 7 evaluates the tree
    Then exactly one rule 7 violation names "internal/x/oar"
    And no rule 7 violation names "internal/host/openpath"

  # proof: in-process; deps: none
  Scenario: Second chromedp importer rejected
    Given an in-memory package graph where "internal/testkit/browser" and "internal/x/browsercdp" import "github.com/chromedp/chromedp"
    And "internal/media/browser/tools" imports "github.com/chromedp/chromedp" in that graph
    When rule 4 runs over the graph
    Then exactly one violation names "internal/media/browser/tools" and rule "single importer"

  # proof: golden; deps: committed composed-profile goldens
  Scenario: Shipped profiles compose no experimental entry
    Given every shipped profile stacked from the bundles under "internal/boot/profile/bundles"
    When each shipped profile is composed
    Then each profile's entry list equals its committed "testdata/composed/<profile>.golden"
    And no composed profile holds an "x." entry, "llm.bedrock", "llm.vertex", "llm.azure-entra" or a web translation provider

  # proof: service:go-toolchain; deps: the lane's Go 1.27.5 toolchain on win.ps1 and wsl.sh
  Scenario: Default build links no cloud module
    Given the repository at HEAD
    When "go list -deps ./cmd/dsh" runs without build tags
    Then the dependency list contains "cmd/dsh"
    And the dependency list contains no AWS, Google Cloud or Azure SDK path

  # proof: in-process; deps: none -- graphs built in the test; each checked by archtest.TaggedRules of its tag
  Scenario: Build-tag rule flags a misplaced cloud import
    Given an in-memory default-build graph where untagged "internal/llm/route" imports "github.com/aws/aws-sdk-go-v2/config"
    And an in-memory "dsh_bedrock" graph where only "internal/llm/provider/bedrock" imports "github.com/aws/aws-sdk-go-v2/config"
    When rule 4 evaluates both graphs
    Then exactly one rule 4 violation names "internal/llm/route" in the default graph
    And rule 4 reports no violation over the "dsh_bedrock" graph

  # proof: service:go-toolchain; deps: the lane's Go 1.27.5 toolchain loads the committed fixture through go/packages (an overlay-only probe in tools/harness-gate runs surface.Read; archtest.SurfaceRules run in process)
  Scenario: Reader finds planted surface violations in source
    Given the committed surface fixture module "tools/harness-gate/surface/testdata/fixture"
    When surface.Read runs on it and the four surface rules evaluate the result
    Then exactly 4 surface violations are reported
    And a "M5 rule 5" violation names 'internal/x/forge/github runs "gh pr merge'
    And a "M5 rule 5" violation names 'internal/x/forge/raw runs "<unresolved> pr view"'
    And a "M5 rule 9" violation names 'llm.fake-signin'
    And a "M5 rule 10" violation names the path "internal/boot/plugins/tool.Run -> internal/boot/plugins/tool.applier.Apply -> internal/boot/config.Service.Apply"
    And the read surface holds the Lookup-resolved verbs "gh pr view" and "glab mr view" and no violation names them

  # proof: service:go-toolchain; deps: the lane's Go 1.27.5 toolchain loads the committed fixture through go/packages with GOWORK=off
  Scenario: Closures stay their own call-graph nodes (P-17)
    Given the committed call-graph fixture module "tools/harness-gate/surface/testdata/calls"
    When surface.Load and Calls run on it
    Then the calls hold the nodes "example.com/calls.Register$1" and "example.com/calls.init$1"
    And no call edge ends at "example.com/calls.Register" or "example.com/calls.init"
    And "example.com/calls.Root8" has a callback edge to "example.com/calls.Register$1"
    And "example.com/calls.Root9" has a callback edge to "example.com/calls.init$1"
    And no path leads from "example.com/calls.Root8" or "example.com/calls.Root9" to "example.com/calls.Service.Apply"
    And "example.com/calls.Root3" reaches "example.com/calls.Service.Apply" as "Root3 -> do -> Root3$1 -> Service.Apply"

  # proof: service:sqlite-embedded; deps: a live boot.Run of the web profile outside any synctest bubble (modernc.org/sqlite in-process on a temp home, loopback port 0, Unix sockets under test directories), bounded by the 120 s ready and 60 s stop timers; the built archcheck merges the routes. The test-only item is named "host.archcheck.fixture": DH-ADR-BOOT-13 admits no archcheck family
  Scenario: Run-time routes keep helper-built and variable patterns
    Given a live web boot with the probe and the test-only item "host.archcheck.fixture" inserted by an overlay layer file
    When the routes are collected and merged by the built archcheck with a surface whose Components map "host.archcheck.fixture" to "internal/x/forge"
    Then every fixture route is listed with its exact method and pattern under component "host.archcheck.fixture"
    And every fixture route gets the package "internal/x/forge"
    And rule 5 reports every fixture route as a write route

  # proof: service:sqlite-embedded; deps: modernc.org/sqlite in-process on a temp home on disk (service:tempfs); loopback TCP on 127.0.0.1 port 0 and Unix-domain sockets under the home and the runtime directory
  Scenario: Live web boot is bounded
    Given a live web boot with no extra item on a temporary home
    Then App.Ready() closed within 120 s
    And (*web.Routes).List() is non-empty
    And the listener under listen.Key reports Mode() == listen.Local
    When the boot is stopped and cleaned up
    Then boot.Run returned output.OK within 60 s

  # proof: service:tempfs; deps: the temp home and two short temp directories on the lane's local disk, Unix-domain sockets and loopback TCP, modernc.org/sqlite in-process
  Scenario: Live web boot keeps its sockets in test directories
    Given a live web boot with no extra item, XDG_RUNTIME_DIR set to "rt" and TMPDIR, TMP and TEMP set to "tmp"
    Then "rt" holds exactly one "dsh-*" directory containing "t.sock"
    And that directory's permission bits are exactly 0700 on POSIX and WSL lanes
    And the home's "run" directory holds host.launch's control socket
    And the bound address parsed from the listener is 127.0.0.1 with a non-zero port
    When the boot is stopped and cleaned up
    Then "rt" holds no "dsh-*" directory
    And XDG_RUNTIME_DIR is back to its value before the boot

  # proof: service:sqlite-embedded; deps: modernc.org/sqlite in-process on temp homes, loopback TCP and Unix sockets for the two live boots; the lane's Go 1.27.5 toolchain builds and runs TestRouteSurface and archcheck
  Scenario: Profiles without host.web are recorded empty, not booted
    Given TestRouteSurface at HEAD
    When it runs for the default build
    Then its output holds a record for each of "base, core, headless, sdk, acp, minimal, offline" with hostWeb false and no route
    And it started only the "web" and "experimental" compositions through bootLive
    And the "web" record has hostWeb true and at least one route
    When the built archcheck is executed directly with -surface "surface-valid.json" -routes "routes-noweb.json" -graph "graph-linked.json"
    Then it exits with status 2
    And its stderr names "the web record has hostWeb false"

  # proof: service:go-toolchain; deps: the lane's Go 1.27.5 toolchain builds archcheck; committed fixture files, read-only
  Scenario: Unattributed route and unmounted registrar rejected
    Given in the committed graph "graph-linked.json" cmd/dsh links "internal/x/forge/status"
    And no record of the committed routes file "routes-valid.json" composes "forge.status"
    When "go build -o <tmp>/archcheck ./internal/testkit/archcheck" runs
    And the built archcheck is executed directly with -surface "surface-valid.json" -routes "routes-unmapped.json" -graph "graph-linked.json"
    Then it exits with status 2
    And its stderr names "route ui.unmapped GET /ui/unmapped"
    When the built archcheck is executed directly with -surface "surface-unmounted.json" -routes "routes-valid.json" -graph "graph-linked.json"
    Then it exits with status 2
    And its stderr names "registrar github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/status"

  # proof: service:go-toolchain; deps: the lane's Go 1.27.5 toolchain on win.ps1 and wsl.sh -- per build tag, go list -deps -json, surface.Read (overlay-only probe), TestRouteSurface and the built archcheck, as archRulesStep runs them; one more live web boot counts (*web.Routes).List()
  Scenario: Reader reads the real routes and access table at HEAD
    Given the repository at HEAD
    When the modules gate's archRulesStep runs the reader, TestRouteSurface and the built archcheck for each of the five ArchTags builds
    Then the default build's merged surface holds the route "GET /api/files/{sid}/list" with package "internal/host/routes/files"
    And the default build's merged surface holds a route of each of "files, jobs, sessions, settings, terminals, workspaces" under "internal/host/routes"
    And the "web" record holds as many routes as a live web boot's (*web.Routes).List() returns
    And in each build the access table archcheck merged has a "reader" role equal to access.SessionRole("reader") and that merged surface passes the four surface rules
    And for each ArchTags build archcheck prints "registrar github.com/smartpcr/agent-plugin/src/harness/internal/ui/gallery: not linked into cmd/dsh" and exits 0 with no violation

  # proof: service:go-toolchain; deps: the lane's Go 1.27.5 toolchain builds archcheck; committed fixture files, read-only
  Scenario: Registrar coverage limited to cmd/dsh (P-28)
    Given in the committed graph "graph-linked.json" cmd/dsh links "internal/host/routes/files" but not "internal/ui/gallery"
    And the committed graph "graph-nodsh.json" lists no "cmd/dsh"
    And no record of the committed routes file "routes-valid.json" composes "ui.gallery"
    And no record of the committed routes file "routes-valid.json" composes "forge.status"
    And a routes file "routes-forge.json" copied from "routes-valid.json" with "forge.status" added to the "web" record
    When the built archcheck is executed directly with -surface "surface-linked.json" -routes "routes-valid.json" -graph "graph-linked.json"
    Then it exits with status 2
    And its stderr names "registrar github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/status"
    And its stdout prints "registrar github.com/smartpcr/agent-plugin/src/harness/internal/ui/gallery: not linked into cmd/dsh"
    When the built archcheck is executed directly with -surface "surface-linked.json" -routes "routes-forge.json" -graph "graph-linked.json"
    Then it exits with status 0
    And its stdout prints "registrar github.com/smartpcr/agent-plugin/src/harness/internal/ui/gallery: not linked into cmd/dsh"
    When the built archcheck is executed directly with -surface "surface-linked.json" -routes "routes-valid.json" -graph "graph-nodsh.json"
    Then it exits with status 2
    And its stderr names "cmd/dsh"

  # proof: service:go-toolchain; deps: the lane's Go 1.27.5 toolchain builds archcheck; committed fixture files, read-only
  Scenario: An empty surface fails closed
    Given the committed archcheck fixtures "surface-empty.json" and "routes-empty.json" hold no route
    When "go build -o <tmp>/archcheck ./internal/testkit/archcheck" runs
    And the built archcheck is executed directly with -surface "surface-empty.json" -routes "routes-empty.json" -graph "graph-linked.json"
    Then it exits with status 2
    And its stderr names "the route list is empty"

  # proof: in-process; deps: none -- graphs and tables built in the test
  Scenario: Viewer rule waits for the share package
    Given an in-memory graph without "internal/x/sessionshare" and an access table without "share-viewer"
    And a second graph that holds "internal/x/sessionshare" with the same table
    When rule 6 evaluates both
    Then the first graph has no rule 6 violation
    And the second graph has exactly one rule 6 violation, naming the missing "share-viewer" row
    When a "share-viewer" row holding "session.prompt" is added to the table and rule 6 evaluates both again
    Then each graph has a rule 6 violation naming "session.prompt"

  # proof: service:repo-files; deps: committed lane records and the git history in the lane checkout, read-only (the PR head of the stage's squash commit is fetched from origin when no local ref holds it). P-55 (1) admits the Windows record win-4fc1a22-20261213T1418Z.txt (exit 1) as the latest Windows run, whose P-54 acceptance the next scenario checks; P-55 (2) admits the WSL lanerun logs under their committed stamp 20261213T1418Z
  Scenario: Both lanes recorded on the final evidence commit
    Given the stage's committed lane records under "docs/stories/harness-DSH-M1/evidence/runs/"
    When their headers and trailers are read
    Then exactly one "win-<sha7>-<UTC>.txt" and one "wsl-<sha7>-<UTC>.txt" gate record name the stage's final evidence commit
    And each gate record has "tree: clean" and a "sha256" line equal to the SHA-256 of the file's preceding bytes
    And the WSL gate record has "exit: 0" and ends "harness-gate: PASSED all 14 gates"
    And the Windows gate record has "exit: 0" or is the one record "win-4fc1a22-20261213T1418Z.txt" P-55 (1) admits, with "exit: 1" and failed gates "test coverage budget" only
    And exactly one "wsl-<sha7>-<UTC>-rehearse.txt" from the same wsl.sh run carries that commit, "exit: 0" and a matching "sha256" line
    And the commit adding these three records adds exactly them and their lane runs' three sealed lanerun logs, named with their gate records' stamps or as P-55 (2) admits, whose exits match the gate records'

  # proof: service:repo-files; deps: committed lane records and the git history in the lane checkout, read-only, plus the PR description through `gh pr view` (an authenticated gh; a failed call fails the step)
  Scenario: The 4fc1a226 Windows record is settled as P-54 records
    Given the committed records "win-4fc1a22-20261213T1418Z.txt" and "wsl-4fc1a22-20261213T1558Z.txt" and Stage 1.3's PR description
    When they are read against the recorded answer to "win-lane-4fc1a226"
    Then the WSL record ends "harness-gate: PASSED all 14 gates"
    And under answer (A) the committed record "p54-4fc1a22-20261213T1713Z.txt" of the 3-of-3 run has a "sha256:" trailer equal to the SHA-256 of every byte before it, and its log section holds an "ok" line for the package of each of "TestReplaceNeverExposesPartialFile, TestScreenFailsDuringASend, TestBudgetStoreAppend", the packages the Windows record failed
    And the PR's "Accepted failures (P-54)" block names each of those tests with an empty diff check and a "-count=3" command whose output ends "ok", and names that record with its sha256 trailer