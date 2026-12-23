// Fixture for TestSeededTreeFailsRule6: archtest rule 6 over a tree where
// internal/host/stream imports the feature package internal/ui/shell. It shares
// the harness module path so the rules apply; GOWORK=off keeps it out of the
// workspace.
module github.com/smartpcr/agent-plugin/src/harness

go 1.27.5
