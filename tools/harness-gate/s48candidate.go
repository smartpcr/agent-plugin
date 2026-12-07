package main

// A DH-S-48 row runs the installed release candidate through its preflight, not
// through a runner wrapper: every acceptance.S48Scenarios row lists
// acceptance.ServiceReleaseCandidate, which S48Probe checks against DSH_BIN,
// DSH_RELEASE_TAG and the dsh-rc.manifest rc-preflight writes beside the
// installed dsh (TestS48ChatRowsPreflightTheReleaseCandidate).
