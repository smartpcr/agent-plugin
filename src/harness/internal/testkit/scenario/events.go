package scenario

// The event types a real dsh writes into every session that no package a
// scenario reads a log with declares: a scenario reading the log a built binary
// wrote (DH-E-STORAGE-2 after its crash) would otherwise refuse it as
// session/unknown-type. A scenario file may import only this package
// (DH-D-UTIL-8), so the declarations come with it.
import (
	_ "github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
)
