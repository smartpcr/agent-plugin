// Command dsh links internal/ui, which imports chromedp: rule 9 fails it.
package main

import (
	_ "time/tzdata"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

func main() { println(ui.Driver) }
