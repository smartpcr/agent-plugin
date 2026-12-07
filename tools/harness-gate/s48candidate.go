package main

// A DH-S-48 run binds its scenarios to the release candidate in the preflight
// gate, never here: every row, Stage 10.3's and Stage 10.4's, carries
// acceptance.ServiceReleaseCandidate, which S48Probe checks against the
// dsh-rc.manifest rc-preflight writes beside DSH_BIN, for DSH_RELEASE_TAG
// (TestS48ChatRowsRunOnlyTheReleaseCandidate).
