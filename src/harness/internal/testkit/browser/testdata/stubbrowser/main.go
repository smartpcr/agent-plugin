// Command stubbrowser stands in for Chromium in the preflight tests of
// internal/testkit/browser; testkit/dshbin builds it.
//
// `--version` prints "Chromium $DSH_STUBBROWSER_VERSION". Any other run is a
// headless start: with DSH_STUBBROWSER_HANG=1 it never answers the DevTools pipe
// and waits until it is killed; otherwise it exits 1 at once.
package main

import (
	"fmt"
	"os"
	"slices"
	"time"
)

func main() {
	if slices.Contains(os.Args[1:], "--version") {
		fmt.Printf("Chromium %s\n", os.Getenv("DSH_STUBBROWSER_VERSION"))
		return
	}
	if os.Getenv("DSH_STUBBROWSER_HANG") == "1" {
		for {
			time.Sleep(time.Hour)
		}
	}
	fmt.Fprintln(os.Stderr, "stubbrowser: no headless mode")
	os.Exit(1)
}
