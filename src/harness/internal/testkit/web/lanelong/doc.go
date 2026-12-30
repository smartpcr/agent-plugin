// Package lanelong holds the browser lane's longest tests. go test runs it
// beside internal/testkit/web, so neither package reaches the time limit of a
// package on a hosted Windows runner. The run contract is web's: go test -tags
// scenario -run '^TestLane' ./internal/testkit/web/...
package lanelong
