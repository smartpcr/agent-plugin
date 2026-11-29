// Fixture for TestSeededTreeFailsRule1: archtest rule 1 over a tree where
// internal/ui/transcript imports goldmark and its test imports bluemonday. It
// shares the harness module path so the rules apply; GOWORK=off keeps it out of
// the workspace, and the replaces point the modules at local stubs so nothing is
// downloaded.
module github.com/smartpcr/agent-plugin/src/harness

go 1.27.4

require (
	github.com/microcosm-cc/bluemonday v1.0.27
	github.com/yuin/goldmark v1.8.7
)

replace (
	github.com/microcosm-cc/bluemonday => ./bluemonday
	github.com/yuin/goldmark => ./goldmark
)
