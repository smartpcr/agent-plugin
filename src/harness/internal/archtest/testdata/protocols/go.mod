// Fixture for TestSeededTreeFailsTheOneImporterRule: M4 rule 1 over a tree where
// internal/world/terminal imports creack/pty beside its owner internal/world/proc.
// The test reads it with loadFixture (go/parser only, no go tool): only the module
// line is used, and it shares the harness module path so the rules apply. The
// require and replace are not read by the test; they only keep the tree a coherent
// module. This nested go.mod also keeps the tree out of the harness module's ./...
// listing.
module github.com/smartpcr/agent-plugin/src/harness

go 1.27.4

require github.com/creack/pty v1.1.24

replace github.com/creack/pty => ./pty
