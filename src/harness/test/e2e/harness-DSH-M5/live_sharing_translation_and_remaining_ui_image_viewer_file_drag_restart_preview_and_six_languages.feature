@story-harness:DSH-M5 @phase-live-sharing-translation-and-remaining-ui @stage-image-viewer-file-drag-restart-preview-and-six-languages @setup-inline
Feature: Image viewer, file drag, restart preview and six languages
  Stage 10.4 of harness:DSH-M5, merged as #907. The first eight scenarios drive
  the product: the settings routes over a temp home's composed config service,
  the committed catalogues and the hosted-image Chrome. The others read what the
  plan says of the merge from #907, its push history, git and test runs on the
  commits the plan names. None starts a lane. "The final evidence commit" is
  93772877 of P-262 *Facts*, unless a step says the block's current H.
  The security reviews' dsh runs go on while git is read, and the two browser
  scenarios, which measure seconds, come last.

  @proof:service:tempfs
  Scenario: Subagent bounds preview names what restarts
    Given a temp home whose "root" tree has the subagent manager's card and load-counting probes
    When the owner previews config.maxActive 4 on "subagent.manager"
    Then the dialog lists exactly "subagent.manager, tool.subagent, subagent.tools, probe"
    And the layer file is byte-identical
    When the owner applies it at the previewed revision
    Then the layer file holds "maxActive: 4"
    And the reload notice names only "subagent.manager"
    And exactly "manager0, tool.subagent, subagent.tools, x.probe-one" unloaded and loaded once

  @proof:service:tempfs
  Scenario: Restart preview stays inside the edited manager's realm
    Given a temp home whose "isolated" tree has the subagent manager's card and load-counting probes
    When the owner previews config.maxActive 4 on "subagent.manager"
    Then the dialog lists exactly "subagent.manager, tool.subagent, subagent.tools, probe"
    When the owner applies it at the previewed revision
    Then exactly "manager0, tool.subagent, subagent.tools, x.probe-one" unloaded and loaded once
    When the owner previews config.maxActive 4 on "iso:subagent.manager"
    Then the dialog lists exactly "iso:subagent.manager, iso:inner:probe"
    When the owner applies it at the previewed revision
    Then exactly "manager2, x.probe-two" unloaded and loaded once

  @proof:service:tempfs
  Scenario: Restart routes refuse a field no card offers
    Given a temp home whose "root" tree has the subagent manager's card and load-counting probes
    When these edits are posted at the current revision:
      | entry            | step    | field            |
      | shell.bash       | preview | config.maxActive |
      | subagent.manager | preview | config.model     |
      | subagent.manager | apply   | config.model     |
      | nowhere          | preview | config.maxActive |
    Then each is refused with 400
    And the layer file is byte-identical
    And nothing was composed or reloaded

  @M5-TC-45 @proof:in-process
  Scenario: The revision decides preview and apply
    Given a config service over an in-memory layer at revision A with a card that offers config.level
    When the owner previews config.level "debug" at A and applies it with that preview's signature
    Then the preview answers 200 and carries revision A
    And the apply answers 200 and one edit is accepted, at revision A
    When the in-memory layer moves to revision B
    Then the same signed apply and a new preview at A each answer 409 "settings/conflict"
    And config.Service.Apply of the accepted edit returns "config/stale"
    And the count of accepted edits is still one

  @proof:service:tempfs
  Scenario: Apply refused at a stale revision
    Given a temp home settings file and a preview of config.level "debug" taken at its revision
    When another writer moves the settings to the next revision
    And the owner applies the preview at the old revision
    Then the answer is 409 "settings/conflict"
    And the settings file is as the other writer left it

  @proof:golden
  Scenario: Catalogue key coverage per namespace matches the committed snapshots
    Given the eight committed catalogue files and their committed key snapshots
    When each catalogue's key set is rendered per namespace
    Then each rendering equals its snapshot byte for byte
    And the "en" and "zh" snapshots contain every namespace any catalogue declares
    And a catalogue whose "zh" lacks a mandatory key fails, naming the language, the namespace and the key

  @proof:in-process
  Scenario: Language matching falls back
    Given a catalogue built in memory with "en, zh, pt"
    Then "pt-BR" matches "pt"
    And "zh-TW" matches "zh"
    And "xx" matches "en"

  @M5-TC-45 @proof:service:chromium @venue:browser-lane
  Scenario: Image opens and file drags out in Chrome
    Given the browser lane and a transcript with one image and one file
    When the user opens the session page with no dialog loaded
    And the user clicks the image
    Then the lightbox shows the image modal
    And the fit view draws the image within the viewport
    When the user drags the file
    Then the drag carries the file's byte route URL
    And the byte route answers the file's bytes

  @proof:service:github-test-repo
  Scenario: Catalogue keys from main do not undo the lanes
    Given gh is signed in and #907 is merged with its history fetched
    When every first-parent commit from the final evidence commit to the completion head is read
    Then each is a clean merge of main, a docs-only commit or a snapshot commit the PR names
    And the snapshots are current on each such merge that changes a catalogue without a refresh after it
    And the PR's snapshot block says none after the final evidence commit
    And each refresh the block lists before it adds to the snapshots exactly the catalogue's new keys
    And the msg package tests pass on the completion head

  @proof:service:github-test-repo
  Scenario: The proof ran on the one commit P-247 selects
    Given gh is signed in and #907 is merged with its history fetched
    When the review id of "a535c79c3bf71bf656443ae222cee5585c95204f" is taken over P-206's nine files
    Then it is the reviewed id, so that commit is N
    And N holds S226's repair "bed9b2e6614e18bb89e727aa93c70ed7333bc7ed" and the alone record of f6a7862a
    And the PR's chain of H starts at N, gives P-256 (5) for each replacement and ends at the block's current H
    And every commit after the completion head is a clean merge of main or a fix of Forge's review crew
    And every run the block counts for a pass names that H in full and none names f6a7862a
    And the PR replaces f6a7862a with nothing accepted and settles the plan gap by P-247

  @proof:service:github-test-repo
  Scenario: The Windows lane ran again with race tests that start
    Given gh is signed in and #907 is merged with its history fetched
    When the race detector's allocation failures are counted in both interrupted records
    Then the first record holds 385 and the second 0
    And no alone file of the first run is committed
    And the PR marks both runs as interruptions and judges no failure of either
    And beside the second launch it quotes the passed race check and the compiler's path

  @proof:service:github-test-repo
  Scenario: The image viewer, preview and language code is proved on Windows and in WSL without a lane
    Given gh is signed in and #907 is merged with its history fetched
    When the proof block's current H, its diff and the coverage pins there and on its merge base are read
    Then every commit after that H up to the completion head is a clean merge of main or changes only docs
    And every commit after the completion head is a clean merge of main or a fix of Forge's review crew
    And the block's packages and pins are those of the diff and no pin was added or raised
    And the PR gives Forge's gates on that H, or that H is the head Forge merged after its gate
    And every run the block records, a superseded one too, covers the packages of its own H with P-256's three commands and declares each own failure, which replaced that H
    And on each host the last Tests run passes every changed package and the ten named tests
    And on each host the last Coverage run and the Pins runs meet every floor and no run has an own failure
    And the Windows runs quote the passed race check and hold no failed start

  @proof:service:github-test-repo
  Scenario: Every Forge gate since 93772877 is accounted for
    Given gh is signed in and #907 is merged with its history fetched
    When Forge's gate history up to the block's cutoff is read from the plan on main, the push history and any log still on this host
    Then the block has the plan's six rows with name, end time, result, digest and failing items
    And every push up to the cutoff has its line and no iteration from 11 on is missing
    And each failing item has one entry of class outside with its failing line and a passing alone run
    And git shows for each entry that its file is not in the diff of the head that failed

  @proof:service:github-test-repo @post-merge
  Scenario: The merge of 907 and the pushes after the cutoff are recorded
    Given gh is signed in and #907 is merged with its history fetched
    When the pushes after the block's cutoff are read
    Then each is a clean merge of main or a fix of Forge's review crew that the merged head holds
    And the block still has the plan's six rows and each entry's diff list
    And this stage's own PR holds the one Late gates line with the cutoff, those pushes, the merge time and the squash commit

  @proof:service:repo-files
  Scenario: Both interrupted lane runs stay filed and no lane file follows them
    Given #907's merged head and main are fetched
    Then the three filed records at the merged head are the blobs the plan names
    And no later non-merge commit of the branch changes the lane records
    And rows 57.10 to 57.12 of DH-S-57.md have a blank Commit cell at the merged head

  @proof:service:github-test-repo
  Scenario: The security review covers the PR head
    Given gh is signed in and #907 is merged with its history fetched
    When the review ids of the reviewed commit and of the completion head are taken over P-206's nine files
    Then one COMMENT review by an independent reviewer agent passes items 1 to 6 with evidence and no later review fails one
    And both review ids are equal and not empty
    And the policy check passes on the completion head against its merge base over the nine files
    And the PR's security review block names every owner of a changed hash and asks for no person's review

  @proof:service:github-test-repo @post-merge
  Scenario: The security review covers the code that merged
    Given gh is signed in and #907 is merged with its history fetched
    When the review ids of the reviewed commit and of the squash commit are taken over P-206's nine files
    Then the policy check passes on the squash commit against its parent over the nine files and the replacing review's further scripts
    And this stage's own PR names in its block both review ids and every owner of a changed hash
    And the block says covered by the passing review, or replaced by a sound review of the squash commit

  @proof:service:go-toolchain
  Scenario: The browser preflight keeps one deadline and names an old browser after a slow version read
    Given checkouts of the final evidence commit and of "06a9c26d22f15e3b81858b71fd57be2302bc08dc"
    When the preflight floor test runs in each with a stub browser whose version read hangs once
    And the preflight floor test runs in each with a stub browser whose version read takes 2 s
    Then both runs on the final evidence commit pass once without a skip
    And on the old commit the hung read fails at browser_test.go:119 with "browser/unavailable" and the slow one at line 131 or 119
    And the final evidence commit changes no other file of testkit/browser than P-228's four

  @proof:service:go-toolchain
  Scenario: The hung-browser test outlasts slow starts
    Given checkouts of the final evidence commit and of "ad81b82a20937e5be0ef5b0aaabd6a11ae33b83e"
    When the hung-browser test runs in each with a stub that three times never reaches its marker
    And the hung-browser test runs on the final evidence commit with its own stub
    Then the old commit fails with "the stub never hung, so no read ended a hung browser"
    And both runs on the final evidence commit pass once without a skip
    And between them testkit/browser changes only by P-229's two lines
