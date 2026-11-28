// Fixture for TestSeededTreeFailsRule9: archtest rule 9 over a tree where
// internal/ui imports chromedp and cmd/dsh links it. It shares the harness module
// path so the rules apply; GOWORK=off keeps it out of the workspace, and the
// replace points chromedp at the local stub so nothing is downloaded.
module github.com/smartpcr/agent-plugin/src/harness

go 1.27.4

require github.com/chromedp/chromedp v0.24.0

replace github.com/chromedp/chromedp => ./chromedp