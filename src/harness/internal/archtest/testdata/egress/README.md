A seeded harness tree for the egress rules of `internal/archtest` (DH-T-UNDICI-8,
DH-T-HOST-19). The files are parsed, never built. `TestSeededTreeFailsTheEgressRules`
asserts the exact findings: every line marked `// seeded:` is reported, and nothing
else is.

`census.golden` is not part of that tree: it is the reviewed egress census of the `dsh`
import graph that `TestEgressCensus` compares with `go list -deps ./cmd/dsh` (DH-T-UTIL-22).

`senders.golden` is not part of it either: the reviewed census of the senders outside
that graph (a tagged-only cloud provider, an unlinked experimental package), each with its
permit kind, checked by `TestSendersHoldAKindInEveryGraph` (C242 rule 1).
