// Fixture for TestSeededTreeFailsTheOneImporterRule: M4 rule 1 over a tree where
// internal/world/terminal imports creack/pty beside its owner internal/world/proc.
// It shares the harness module path so the rules apply; GOWORK=off keeps it out of
// the workspace, and the replace points creack/pty at the local stub so nothing is
// downloaded.
module github.com/smartpcr/agent-plugin/src/harness

go 1.27.4

require github.com/creack/pty v1.1.24

replace github.com/creack/pty => ./pty
